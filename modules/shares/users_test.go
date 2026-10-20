package shares

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// runSteps runs steps in order and reports whether any changed something.
func runSteps(t *testing.T, c *agent.Local, steps []agent.Step) bool {
	t.Helper()
	changed := false
	for _, s := range steps {
		raw, err := json.Marshal(s.Input)
		if err != nil {
			t.Fatal(err)
		}
		out, err := c.Call(context.Background(), s.Op, raw, agent.CallOptions{})
		if err != nil {
			t.Fatalf("%s: %v", s.Op, err)
		}
		var res agent.Result
		if err := json.Unmarshal(out, &res); err == nil && res.Changed {
			changed = true
		}
	}
	return changed
}

func TestUserSteps(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	family := store.ID("shgroup_01k7000000000000000000000001")
	groups := map[store.ID]GroupSpec{family: {Name: "family"}}
	alice := UserSpec{Name: "alice", FullName: "Alice", Groups: []store.ID{family, "shgroup_01k7000000000000000000000009"}}
	acct := userAccount{Groups: groups, Password: "correct horse", Samba: true}

	steps := append(groupSteps(groups[family]), userSteps(alice, acct)...)
	if !runSteps(t, c, steps) {
		t.Fatal("making the user changed nothing")
	}
	u, err := m.Backend().Users.LookupUser(ctx, unixUser("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(u.Groups, sharesGroup) || !slices.Contains(u.Groups, unixGroup("family")) {
		t.Errorf("alice's groups = %v; a group that is gone must be left out", u.Groups)
	}
	if runSteps(t, c, steps) {
		t.Error("making the user again changed something")
	}
	passdb, _ := m.Backend().Files.ReadFile(ctx, simPassdb, maxConfig)
	if !strings.Contains(string(passdb), unixUser("alice")+":U:correct horse") {
		t.Errorf("passdb = %q", passdb)
	}

	alice.Disabled = true
	if !runSteps(t, c, userSteps(alice, acct)) {
		t.Error("disabling the user changed nothing")
	}
	if !runSteps(t, c, append(userDeleteSteps(alice, true), groupDeleteSteps(groups[family])...)) {
		t.Error("removing the user changed nothing")
	}
	if _, err := m.Backend().Users.LookupUser(ctx, unixUser("alice")); err == nil {
		t.Error("alice's Linux user is still there")
	}
	if passdb, _ := m.Backend().Files.ReadFile(ctx, simPassdb, maxConfig); len(passdb) != 0 {
		t.Errorf("passdb after the removal = %q", passdb)
	}
}

func TestUserStepsWithoutSamba(t *testing.T) {
	steps := userSteps(UserSpec{Name: "bob"}, userAccount{})
	for _, s := range steps {
		if s.Op == EnsureSambaUser.Name() {
			t.Fatal("a Samba account is made before Samba is installed")
		}
	}
	for _, s := range userDeleteSteps(UserSpec{Name: "bob"}, false) {
		if s.Op == DeleteSambaUser.Name() {
			t.Fatal("a Samba account is removed without Samba")
		}
	}
}
