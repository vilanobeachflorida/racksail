package remote

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A copy keeps root, the IDs below 100 no one here has, the users group
// and the IDs from 1000 of people's own users and groups and of no one,
// and refuses those this server keeps for itself: those below 100 its
// users and groups have, all from 100 to 999, which packages are given
// as they come, system users' and groups' and names the system keeps from
// 1000 on, its accounts' and the ranges from 60000 on.
func TestOwnerPolicy(t *testing.T) {
	p := ownerPolicy{
		users: map[int]system.User{
			0:     {Name: "root", UID: 0, System: true},
			33:    {Name: "www-data", UID: 33, System: true},
			990:   {Name: "racksail", UID: 990, System: true},
			1000:  {Name: "admin", UID: 1000},
			1500:  {Name: "backupd", UID: 1500, System: true},
			1600:  {Name: "postgres", UID: 1600},
			20001: {Name: "acme", UID: 20001},
		},
		groups: map[int]system.Group{
			0:    {Name: "root", GID: 0, System: true},
			27:   {Name: "sudo", GID: 27, System: true},
			100:  {Name: "users", GID: 100, System: true},
			1000: {Name: "admin", GID: 1000},
			1700: {Name: "docker", GID: 1700},
			1800: {Name: "media", GID: 1800, System: true},
		},
	}
	for _, c := range []struct {
		id        int
		user, grp bool
		why       string
	}{
		{0, true, true, "root, where the source has it"},
		{99, true, true, "Unraid's nobody, which no one here is"},
		{100, false, true, "a user ID packages are given, and the users group"},
		{33, false, true, "www-data's user"},
		{27, true, false, "sudo's group"},
		{101, false, false, "no one's yet, but a package's user's or group's later"},
		{990, false, false, "the panel's own user"},
		{999, false, false, "the last of those packages are given"},
		{1000, true, true, "a person's own user and group"},
		{1500, false, true, "a system user above 1000"},
		{1600, false, true, "a user with a name the system keeps"},
		{1700, true, false, "the docker group, whose name the system keeps"},
		{1800, true, false, "a system group above 1000"},
		{1900, true, true, "no one here"},
		{20000, false, false, "the first of the accounts' IDs"},
		{20001, false, false, "an account's"},
		{59999, false, false, "the last of the accounts' IDs"},
		{60000, false, false, "the first of systemd's own"},
		{65534, false, false, "nobody here"},
		{100000, false, false, "a subordinate ID"},
		{-1, false, false, "no ID at all"},
	} {
		if got := p.userKept(c.id); got != c.user {
			t.Errorf("user %d kept = %v: %s", c.id, got, c.why)
		}
		if got := p.groupKept(c.id); got != c.grp {
			t.Errorf("group %d kept = %v: %s", c.id, got, c.why)
		}
	}
}

// What find prints is read entry by entry, each ending with a NUL: the
// IDs and the path below what was copied, which may hold spaces and
// newlines; an entry that isn't one is passed over, and an entry longer
// than any name stops the reading.
func TestReadListing(t *testing.T) {
	got := recordOwners{}
	c := &ownedCopy{owners: got, policy: &ownerPolicy{users: map[int]system.User{}, groups: map[int]system.Group{100: {Name: "users", GID: 100}}}}
	n, err := c.readListing(strings.NewReader("99 100 \x0099 100 a dir/with\nnewline\x00garbage\x000 0 root.pid\x0099 100 last"))
	if err != nil || n != 4 {
		t.Fatalf("read %d entries: %v", n, err)
	}
	want := map[string][2]int{".": {99, 100}, "a dir/with\nnewline": {99, 100}, "root.pid": {0, 0}, "last": {99, 100}}
	if len(got) != len(want) {
		t.Errorf("owned %v", got)
	}
	for name, ids := range want {
		if got[name] != ids {
			t.Errorf("%q has %v, not %v", name, got[name], ids)
		}
	}
	if _, err := c.readListing(strings.NewReader("99 100 " + strings.Repeat("x", maxListedName) + "\x00")); err == nil {
		t.Error("an entry longer than any name was read")
	}
}

// What has an owner this server keeps for itself is given the migration
// user, as an earlier copy may have left it with other owners, and is
// counted refused only when the copy has it.
func TestRefusedOwnersAreTheMigrationUsers(t *testing.T) {
	policy := &ownerPolicy{users: map[int]system.User{}, groups: map[int]system.Group{}}
	got := recordOwners{}
	c := &ownedCopy{owners: got, policy: policy, mine: [2]int{990, 990}}
	for _, e := range []struct {
		rel      string
		uid, gid int
	}{{"", 99, 99}, {"app.pid", 500, 500}, {"run/app.sock", 20001, 99}, {"again.pid", 500, 500}} {
		if err := c.set(e.rel, e.uid, e.gid); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string][2]int{".": {99, 99}, "app.pid": {990, 990}, "run/app.sock": {990, 990}, "again.pid": {990, 990}}
	for name, ids := range want {
		if got[name] != ids {
			t.Errorf("%q has %v, not %v", name, got[name], ids)
		}
	}
	if c.st.Set != 1 || c.st.Refused != 3 || len(c.st.RefusedOwners) != 2 || c.st.RefusedOwners[0] != "500:500" || c.st.RefusedOwners[1] != "20001:99" {
		t.Errorf("stats = %+v", c.st)
	}
	// What the copy left out isn't named among the owners refused.
	gone := &ownedCopy{owners: missingOwners{}, policy: policy, mine: [2]int{990, 990}}
	if err := gone.set("cache/thumb.jpg", 500, 500); err != nil || gone.st.Missing != 1 || gone.st.Refused != 0 || len(gone.st.RefusedOwners) != 0 {
		t.Errorf("what the copy doesn't have: %+v, %v", gone.st, err)
	}
}

// recordOwners is a tree that only notes the owners asked for.
type recordOwners map[string][2]int

func (r recordOwners) SetOwnerIDs(name string, uid, gid int) error {
	r[name] = [2]int{uid, gid}
	return nil
}

// missingOwners is a tree that has none of the names asked for.
type missingOwners struct{}

func (missingOwners) SetOwnerIDs(string, int, int) error { return system.ErrNotFound }
