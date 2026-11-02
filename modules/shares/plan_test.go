package shares

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// homeWorld is a family's server: a media share, a Time Machine share, a
// guest share reached over WebDAV too, and one whose volume isn't there
// yet.
func homeWorld() world {
	alice, bob, gone := store.ID("shuser_01k7000000000000000000000001"), store.ID("shuser_01k7000000000000000000000002"), store.ID("shuser_01k7000000000000000000000009")
	carol := store.ID("shuser_01k7000000000000000000000003")
	family := store.ID("shgroup_01k7000000000000000000000001")
	return world{
		Settings: settings{Workgroup: "HOME", ServerString: "Basement NAS"},
		Users: map[store.ID]UserSpec{
			alice: {Name: "alice", Groups: []store.ID{family}},
			bob:   {Name: "bob", Groups: []store.ID{family}},
			carol: {Name: "carol", Groups: []store.ID{family}, Disabled: true},
		},
		Groups: map[store.ID]GroupSpec{family: {Name: "family"}},
		Shares: []shareView{
			{ID: "share_01k7000000000000000000000001", Path: tankShares + "share_media/data", Snapshots: "btrfs", Spec: ShareSpec{
				Name: "Media", Description: "Films and music", Protocols: Protocols{SMB: true, NFS: true, WebDAV: true},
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
			{ID: "share_01k7000000000000000000000005", Path: deepShares + "share_photos/data", Snapshots: "zfs", Dataset: "deep/shares/share_photos/data",
				Spec: ShareSpec{
					Name: "Photos", Protocols: Protocols{SMB: true, NFS: true}, Snapshots: Snapshots{Enabled: true, Schedule: ScheduleHourly},
					Access: []Grant{{Group: family, Access: AccessWrite}},
					NFS:    NFSSettings{Clients: []NFSClient{{Network: "192.168.1.0/24", Squash: SquashRoot}}},
				}},
			// A folder taken in place takes no snapshots, whatever its
			// settings say.
			{ID: "share_01k7000000000000000000000006", Path: "/mnt/racksail/array/Movies", Spec: ShareSpec{
				Name: "Movies", Protocols: Protocols{SMB: true}, Guest: GuestRead, Snapshots: Snapshots{Enabled: true},
			}},
		},
	}
}

const deepShares = "/mnt/racksail/deep/shares/"

func TestWorldRendersTheHomeServer(t *testing.T) {
	w := homeWorld()
	golden(t, "world/smb.conf", renderSamba(w.samba()))
	golden(t, "world/users.map", renderUserMap(w.userMap()))
	golden(t, "world/httpd.conf", renderWebDAV(w.webdav()))
	media, _ := w.share("share_01k7000000000000000000000001")
	golden(t, "world/media.exports", renderExport(media.export(), 998))
	photos, _ := w.share("share_01k7000000000000000000000005")
	e := photos.export()
	e.Filesystem = true
	golden(t, "world/photos.exports", renderExport(e, 998))
}

func TestWorldSamba(t *testing.T) {
	c := homeWorld().samba()
	if !c.Global.Guests || !c.Global.Fruit {
		t.Errorf("global = %+v; the Public share lets guests in and TimeMachine is for Macs", c.Global)
	}
	var names []string
	for _, s := range c.Shares {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"Media", "TimeMachine", "Public", "Photos", "Movies"}) {
		t.Errorf("shares = %v; the one without a volume stays out", names)
	}
	media := c.Shares[0]
	if !slices.Equal(media.Write, []string{unixUser("alice")}) || !slices.Equal(media.Read, []string{"@" + unixGroup("family")}) {
		t.Errorf("Media's access = read %v, write %v; a gone user stays out", media.Read, media.Write)
	}
	if media.SnapDir != snapshotDir(tankShares+"share_media/data") || !media.Recycle {
		t.Errorf("Media = %+v", media)
	}
	if tm := c.Shares[1]; tm.TimeMachineMax != 1<<40 {
		t.Errorf("Time Machine's limit = %d, want the share's quota", tm.TimeMachineMax)
	}
	// A ZFS dataset's snapshots are its own, in its .zfs directory.
	if photos := c.Shares[3]; photos.SnapDir != deepShares+"share_photos/data/.zfs/snapshot" {
		t.Errorf("Photos' snapshots are in %q", photos.SnapDir)
	}
	if movies := c.Shares[4]; movies.SnapDir != "" {
		t.Errorf("a folder taken in place has snapshots in %q", movies.SnapDir)
	}
}

func TestWorldWebDAV(t *testing.T) {
	shares := homeWorld().webdav()
	if len(shares) != 2 || shares[0].Name != "Media" || shares[1].Name != "Public" {
		t.Fatalf("WebDAV shares = %+v", shares)
	}
	if !shares[1].GuestRead {
		t.Error("guests can't read the guest share over WebDAV")
	}
	if !slices.Equal(shares[0].ReadGroups, []string{"family"}) || !slices.Equal(shares[0].WriteUsers, []string{"alice"}) {
		t.Errorf("Media over WebDAV = %+v", shares[0])
	}
}

func TestWorldUses(t *testing.T) {
	w := homeWorld()
	if !w.uses(smb) || !w.uses(nfs) || !w.uses(webdav) {
		t.Error("the home server uses SMB, NFS and WebDAV")
	}
	w.Shares = w.Shares[1:2]
	if !w.uses(smb) || w.uses(nfs) || w.uses(webdav) {
		t.Error("a Time Machine share alone uses SMB alone")
	}
}

// While the hosting module holds an account back, nobody reaches its
// shares, Macs aren't told of them, and its share users can't sign in;
// the server's own shares and users are as they were.
func TestWorldHoldsSuspendedAccountsBack(t *testing.T) {
	w := homeWorld()
	acct := store.ID("acct_01k7000000000000000000000001")
	jo, staff := store.ID("shuser_01k7000000000000000000000007"), store.ID("shgroup_01k7000000000000000000000007")
	w.Users[jo] = UserSpec{Name: "jo", Groups: []store.ID{staff}}
	w.Groups[staff] = GroupSpec{Name: "staff"}
	w.Shares = append(w.Shares, shareView{ID: "share_01k7000000000000000000000008", Scope: store.AccountScope(acct), Path: tankShares + "share_shop/data", Spec: ShareSpec{
		Name: "Shop", Protocols: Protocols{SMB: true, WebDAV: true}, Guest: GuestRead, TimeMachine: TimeMachine{Enabled: true},
		Access: []Grant{{User: jo, Access: AccessWrite}, {Group: staff, Access: AccessRead}},
	}})
	shop := func(w world) (sambaShare, bool) {
		c := w.samba()
		i := slices.IndexFunc(c.Shares, func(s sambaShare) bool { return s.Name == "Shop" })
		if i < 0 {
			return sambaShare{}, false
		}
		return c.Shares[i], true
	}
	if s, ok := shop(w); !ok || s.Held || !slices.Contains(w.bonjourShares(), "Shop") || len(w.webdav()) != 3 || !w.signsIn(jo) {
		t.Fatalf("before the suspension: %+v", s)
	}
	w.Held, w.HeldUsers = map[store.ID]bool{acct: true}, map[store.ID]bool{jo: true}
	s, ok := shop(w)
	if !ok || !s.Held {
		t.Errorf("the suspended account's share is served: %+v", s)
	}
	if conf := string(renderSamba(w.samba())); !strings.Contains(conf, "[Shop]\n   path = "+tankShares+"share_shop/data\n") ||
		!strings.Contains(conf[strings.Index(conf, "[Shop]"):], "available = no") {
		t.Errorf("smb.conf lets people into the suspended account's share:\n%s", conf)
	}
	if slices.Contains(w.bonjourShares(), "Shop") {
		t.Error("Macs are told of the suspended account's Time Machine share")
	}
	if dav := w.webdav(); len(dav) != 2 || slices.ContainsFunc(dav, func(s webdavShare) bool { return s.Name == "Shop" }) {
		t.Errorf("the WebDAV server serves %+v", dav)
	}
	if w.signsIn(jo) || len(w.membersOf(staff)) != 0 || !w.signsIn("shuser_01k7000000000000000000000001") {
		t.Error("the suspended account's user may sign in, or the server's may not")
	}
}

func TestMembersOf(t *testing.T) {
	w := homeWorld()
	if got := w.membersOf("shgroup_01k7000000000000000000000001"); !slices.Equal(got, []string{"alice", "bob"}) {
		t.Errorf("family's members who may sign in = %v", got)
	}
}

func TestSettingsAllowed(t *testing.T) {
	if got := (settings{}).allowed(); len(got) != len(localNetworks) || got[0] != netip.MustParsePrefix("10.0.0.0/8") {
		t.Errorf("the default networks = %v", got)
	}
	got := settings{AllowFrom: []string{"203.0.113.7", "0.0.0.0/0", "bogus"}}.allowed()
	if want := []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("0.0.0.0/0")}; !slices.Equal(got, want) {
		t.Errorf("allowed = %v, want %v", got, want)
	}
}
