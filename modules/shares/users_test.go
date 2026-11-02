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
	acct := userAccount{Groups: groups, Password: "correct horse"}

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
	signIns, _ := m.Backend().Files.ReadFile(ctx, webdavUsersFile, maxConfig)
	if strings.Contains(string(signIns), "alice:") {
		t.Errorf("a user who is turned off can still sign in over WebDAV:\n%s", signIns)
	}
	if !runSteps(t, c, append(userDeleteSteps(alice), groupDeleteSteps(groups[family])...)) {
		t.Error("removing the user changed nothing")
	}
	if _, err := m.Backend().Users.LookupUser(ctx, unixUser("alice")); err == nil {
		t.Error("alice's Linux user is still there")
	}
	if passdb, _ := m.Backend().Files.ReadFile(ctx, simPassdb, maxConfig); len(passdb) != 0 {
		t.Errorf("passdb after the removal = %q", passdb)
	}
}

// Before Samba is installed a user's Samba account waits, and before
// Apache is their WebDAV sign-in; once Apache is there it is kept.
func TestUserStepsWithoutSamba(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	bob := UserSpec{Name: "bob"}
	if !runSteps(t, c, userSteps(bob, userAccount{Password: "correct horse"})) {
		t.Fatal("making the user changed nothing")
	}
	if passdb, err := m.Backend().Files.ReadFile(ctx, simPassdb, maxConfig); err == nil {
		t.Errorf("a Samba account was made without Samba: %q", passdb)
	}
	if fileThere(ctx, m, webdavUsersFile) {
		t.Error("a WebDAV sign-in was made without Apache")
	}
	install(t, c, "apache2")
	if !runSteps(t, c, userSteps(bob, userAccount{Password: "correct horse"})) {
		t.Fatal("making the user's sign-in with Apache there changed nothing")
	}
	signIns, err := m.Backend().Files.ReadFile(ctx, webdavUsersFile, maxConfig)
	if err != nil || !strings.HasPrefix(string(signIns), "bob:$2y$") {
		t.Fatalf("WebDAV sign-ins = %q, %v", signIns, err)
	}
	if runSteps(t, c, userSteps(bob, userAccount{Password: "correct horse", SetPassword: true})) {
		t.Error("giving the same password again changed something")
	}
	if !runSteps(t, c, userSteps(bob, userAccount{Password: "battery staple", SetPassword: true})) {
		t.Error("a new password changed nothing")
	}
	if !runSteps(t, c, userDeleteSteps(bob)) {
		t.Error("removing the user changed nothing")
	}
	if signIns, _ := m.Backend().Files.ReadFile(ctx, webdavUsersFile, maxConfig); strings.Contains(string(signIns), "bob:") {
		t.Errorf("bob can still sign in over WebDAV: %q", signIns)
	}
}
