package shares

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// homeWorld is a family's server: a media share, a Time Machine share, a
// guest share and an NFS export for a media player.
func homeWorld() world {
	alice, bob, gone := store.ID("shuser_01k7000000000000000000000001"), store.ID("shuser_01k7000000000000000000000002"), store.ID("shuser_01k7000000000000000000000009")
	family := store.ID("shgroup_01k7000000000000000000000001")
	return world{
		Workgroup: "HOME", ServerString: "Basement NAS",
		Users: map[store.ID]UserSpec{
			alice: {Name: "alice", Groups: []store.ID{family}},
			bob:   {Name: "bob", Groups: []store.ID{family}},
		},
		Groups: map[store.ID]GroupSpec{family: {Name: "family"}},
		Shares: []shareView{
			{ID: "share_01k7000000000000000000000001", Path: tankShares + "share_media/data", Spec: ShareSpec{
				Name: "Media", Description: "Films and music", Protocols: Protocols{SMB: true, NFS: true},
				Access:     []Grant{{User: alice, Access: AccessWrite}, {Group: family, Access: AccessRead}, {User: gone, Access: AccessWrite}},
				RecycleBin: RecycleBin{Enabled: true, KeepDays: 30}, Snapshots: Snapshots{Enabled: true},
				NFS: NFSSettings{Clients: []NFSClient{{Network: "192.168.1.40", ReadOnly: true}}},
			}},
			{ID: "share_01k7000000000000000000000002", Path: tankShares + "share_tm/data", Spec: ShareSpec{
				Name: "TimeMachine", Protocols: Protocols{SMB: true}, Hidden: true, QuotaBytes: 1 << 40,
				Access:      []Grant{{User: alice, Access: AccessWrite}, {User: bob, Access: AccessWrite}},
				TimeMachine: TimeMachine{Enabled: true},
			}},
			{ID: "share_01k7000000000000000000000003", Path: tankShares + "share_public/data", Spec: ShareSpec{
				Name: "Public", Protocols: Protocols{SMB: true, WebDAV: true}, Guest: GuestWrite,
			}},
			{ID: "share_01k7000000000000000000000004", Spec: ShareSpec{
				Name: "Pending", Protocols: Protocols{SMB: true, NFS: true},
				NFS: NFSSettings{Clients: []NFSClient{{Network: "192.168.1.0/24"}}},
			}},
		},
	}
}

func TestWorldRendersTheHomeServer(t *testing.T) {
	w := homeWorld()
	golden(t, "world/smb.conf", renderSamba(w.samba()))
	golden(t, "world/users.map", renderUserMap(w.userMap()))
	golden(t, "world/racksail.exports", renderExports(w.exports()))
}

func TestWorldSamba(t *testing.T) {
	c := homeWorld().samba()
	if !c.Global.Guests || !c.Global.Fruit {
		t.Errorf("global = %+v, want guests and the Apple extensions", c.Global)
	}
	names := make([]string, len(c.Shares))
	for i, s := range c.Shares {
		names[i] = s.Name
	}
	if !slices.Equal(names, []string{"Media", "TimeMachine", "Public"}) {
		t.Fatalf("shares = %v; a share without its volume yet must be left out", names)
	}
	media := c.Shares[0]
	if !slices.Equal(media.Write, []string{unixUser("alice")}) || !slices.Equal(media.Read, []string{"@" + unixGroup("family")}) {
		t.Errorf("media's lists = %v, %v; a grant to a user who is gone must be dropped", media.Write, media.Read)
	}
	if media.SnapDir != tankShares+"share_media/snapshots" || !media.Recycle {
		t.Errorf("media = %+v", media)
	}
	if tm := c.Shares[1]; !tm.TimeMachine || tm.TimeMachineMax != 1<<40 {
		t.Errorf("Time Machine without its own cap takes the share's quota: %+v", tm)
	}
}

func TestWorldNeeds(t *testing.T) {
	w := homeWorld()
	if !w.needsSamba() || !w.needsNFS() {
		t.Error("the home server needs Samba and NFS")
	}
	w.Shares = w.Shares[1:3]
	if w.needsNFS() {
		t.Error("NFS is needed without an NFS share")
	}
	if len(w.exports()) != 0 {
		t.Error("exports without an NFS share")
	}
}
