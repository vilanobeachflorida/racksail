package shares

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// world is what the module's shared files are rendered from: every share,
// share user and share group as the change set being planned leaves them,
// and the module's settings. smb.conf, the username map and the WebDAV
// server's files each hold all of them, so any one resource's plan renders
// them whole.
type world struct {
	Settings settings
	Shares   []shareView
	Users    map[store.ID]UserSpec
	Groups   map[store.ID]GroupSpec
	// Held are the accounts the hosting module holds back, suspended or
	// terminated, and HeldUsers their share users: nobody reaches the
	// accounts' shares and their share users can't sign in until they are
	// let go.
	Held      map[store.ID]bool
	HeldUsers map[store.ID]bool
}

// held reports whether whom a resource belongs to is held back.
func (w world) held(scope store.Scope) bool {
	return scope.Level == store.ScopeAccount && w.Held[scope.ID]
}

// signsIn reports whether a share user may sign in: they aren't turned
// off, and their account isn't held back.
func (w world) signsIn(id store.ID) bool {
	u, ok := w.Users[id]
	return ok && !u.Disabled && !w.HeldUsers[id]
}

// shareView is a share with where its data is.
type shareView struct {
	ID    store.ID
	Scope store.Scope
	Spec  ShareSpec
	// Path is its volume's directory; empty until the storage module was
	// asked for the volume, which keeps the share out of the files.
	Path string
	// Snapshots is how the volume takes snapshots, btrfs or zfs, and
	// Dataset a ZFS volume's dataset, as the storage module says.
	Snapshots string
	Dataset   string
}

// snapDir is where Samba finds the share's snapshots: in the ZFS
// dataset's own .zfs/snapshot directory, or in the directory beside a
// Btrfs subvolume the module takes them in; empty for a volume that takes
// none.
func (s shareView) snapDir() string {
	switch s.Snapshots {
	case "zfs":
		return path.Join(s.Path, ".zfs", "snapshot")
	case "btrfs":
		return snapshotDir(s.Path)
	}
	return ""
}

// settings are the module's settings, as its manifest's schema describes
// them.
type settings struct {
	Workgroup    string   `json:"workgroup,omitempty"`
	ServerString string   `json:"serverString,omitempty"`
	AllowFrom    []string `json:"allowFrom,omitempty"`
	WebDAVHost   string   `json:"webdavHost,omitempty"`
	// MDNS and WSDiscovery announce the server to Macs and to Windows
	// computers; each is on unless it is turned off.
	MDNS        *bool `json:"mdns,omitempty"`
	WSDiscovery *bool `json:"wsDiscovery,omitempty"`
	// LockoutAttempts wrong passwords within LockoutMinutes lock a share
	// user out for LockoutMinutes.
	LockoutAttempts int `json:"lockoutAttempts,omitempty"`
	LockoutMinutes  int `json:"lockoutMinutes,omitempty"`
}

// announceMacs reports whether Avahi announces the server and its shares
// to Macs over Bonjour.
func (s settings) announceMacs() bool { return s.MDNS == nil || *s.MDNS }

// announceWindows reports whether wsdd announces the server to Windows
// computers with WS-Discovery.
func (s settings) announceWindows() bool { return s.WSDiscovery == nil || *s.WSDiscovery }

// localNetworks are where SMB and NFS clients may connect from unless the
// settings say otherwise: the private and link-local networks, so a server
// on the internet never offers its shares to it by default.
var localNetworks = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10"}

// allowed returns the networks SMB and NFS clients may connect from.
func (s settings) allowed() []netip.Prefix {
	list := s.AllowFrom
	if len(list) == 0 {
		list = localNetworks
	}
	var out []netip.Prefix
	for _, n := range list {
		if p, err := netip.ParsePrefix(n); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(n); err == nil {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

// moduleID is the module's id, which its core.module resource carries.
const moduleID = "shares"

// moduleSettings reads the module's settings from its core.module resource
// as rd has it, with their defaults.
func moduleSettings(ctx context.Context, rd store.Reader) (settings, error) {
	var s settings
	objs, _, err := modules.Kind.List(ctx, rd, store.Query{Index: map[string]string{"module": moduleID}, Limit: 1})
	if err != nil || len(objs) == 0 {
		return s, err
	}
	raw, err := json.Marshal(objs[0].Spec.Settings)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return settings{}, fmt.Errorf("reading the shares module's settings: %w", err)
	}
	return s, nil
}

// loadWorld reads the world as rd has it. Volumes come from the storage
// module; a share whose volume it can't say yet has no path. Which accounts
// are held back comes from the hosting module's suspensions, and without
// them none is.
func loadWorld(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, suspensions capabilities.AccountSuspensions) (world, error) {
	w := world{Users: map[store.ID]UserSpec{}, Groups: map[store.ID]GroupSpec{}, Held: map[store.ID]bool{}, HeldUsers: map[store.ID]bool{}}
	var err error
	if w.Settings, err = moduleSettings(ctx, rd); err != nil {
		return w, err
	}
	asked := map[store.ID]bool{}
	isHeld := func(scope store.Scope) (bool, error) {
		if suspensions == nil || scope.Level != store.ScopeAccount {
			return false, nil
		}
		if !asked[scope.ID] {
			asked[scope.ID] = true
			_, held, err := suspensions.Suspension(ctx, rd, scope.ID)
			if err != nil {
				return false, fmt.Errorf("asking whether the account %s is suspended: %w", scope.ID, err)
			}
			w.Held[scope.ID] = held
		}
		return w.Held[scope.ID], nil
	}
	if err := each(ctx, rd, User, func(o *store.Object[UserSpec, UserStatus]) error {
		w.Users[o.ID] = o.Spec
		held, err := isHeld(o.Scope)
		w.HeldUsers[o.ID] = held
		return err
	}); err != nil {
		return w, err
	}
	if err := each(ctx, rd, Group, func(o *store.Object[GroupSpec, GroupStatus]) error {
		w.Groups[o.ID] = o.Spec
		return nil
	}); err != nil {
		return w, err
	}
	err = each(ctx, rd, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		v := shareView{ID: o.ID, Scope: o.Scope, Spec: o.Spec}
		if _, err := isHeld(o.Scope); err != nil {
			return err
		}
		if storage != nil {
			vol, _, err := shareVolume(ctx, rd, storage, o.ID)
			if err != nil {
				return err
			}
			v.Path, v.Snapshots, v.Dataset = vol.Path, vol.Snapshots, vol.Dataset
		}
		w.Shares = append(w.Shares, v)
		return nil
	})
	slices.SortFunc(w.Shares, func(a, b shareView) int { return strings.Compare(string(a.ID), string(b.ID)) })
	return w, err
}

// shareVolume is the volume the storage module keeps a share's data in;
// false before it was asked for one.
func shareVolume(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, share store.ID) (capabilities.StorageVolume, bool, error) {
	vols, err := storage.Volumes(ctx, rd, share)
	if err != nil {
		return capabilities.StorageVolume{}, false, fmt.Errorf("asking the storage module where %s keeps its data: %w", share, err)
	}
	for _, v := range vols {
		if v.Name == volumeName {
			return v, true, nil
		}
	}
	return capabilities.StorageVolume{}, false, nil
}

// volumePath is where the storage module keeps a share's data; empty
// before it was asked for the volume.
func volumePath(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, share store.ID) (string, error) {
	v, _, err := shareVolume(ctx, rd, storage, share)
	return v.Path, err
}

// each calls fn for every resource of a kind that isn't being deleted.
func each[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], fn func(*store.Object[S, T]) error) error {
	q := store.Query{Kind: kind.Name(), Limit: store.MaxLimit}
	for {
		objs, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return err
		}
		for _, o := range objs {
			if o.Deleted() {
				continue
			}
			if err := fn(o); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		q.Cursor = next
	}
}

// member returns the name smb.conf knows a grant's user or group by;
// false when the grant names one that is gone.
func (w world) member(g Grant) (string, bool) {
	if g.User != "" {
		u, ok := w.Users[g.User]
		return unixUser(u.Name), ok
	}
	grp, ok := w.Groups[g.Group]
	return "@" + unixGroup(grp.Name), ok
}

// samba is smb.conf's configuration for the world, before hooks patch it.
func (w world) samba() sambaConfig {
	c := sambaConfig{Global: sambaGlobal{Workgroup: w.Settings.Workgroup, ServerString: w.Settings.ServerString}}
	for _, s := range w.Shares {
		spec := s.Spec
		if !spec.Protocols.SMB || s.Path == "" {
			continue
		}
		share := sambaShare{
			Name: spec.Name, Comment: spec.Description, Path: s.Path,
			ReadOnly: spec.ReadOnly, Hidden: spec.Hidden, Guest: spec.guest(),
			Recycle: spec.RecycleBin.Enabled, Open: spec.OpenFiles, Held: w.held(s.Scope),
		}
		for _, g := range spec.Access {
			name, ok := w.member(g)
			if !ok {
				continue
			}
			if g.Access == AccessWrite {
				share.Write = append(share.Write, name)
			} else {
				share.Read = append(share.Read, name)
			}
		}
		if tm := spec.TimeMachine; tm.Enabled {
			share.TimeMachine = true
			share.TimeMachineMax = tm.MaxBytes
			if share.TimeMachineMax == 0 {
				share.TimeMachineMax = spec.QuotaBytes
			}
		}
		if spec.Snapshots.Enabled {
			share.SnapDir = s.snapDir()
		}
		if share.Guest != GuestOff {
			c.Global.Guests = true
		}
		if share.TimeMachine {
			c.Global.Fruit = true
		}
		c.Shares = append(c.Shares, share)
	}
	return c
}

// userMap is Samba's username map for the world's users.
func (w world) userMap() []userMapping {
	var out []userMapping
	for _, u := range w.Users {
		out = append(out, userMapping{Unix: unixUser(u.Name), Name: u.Name})
	}
	slices.SortFunc(out, func(a, b userMapping) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// export is a share's NFS export.
func (s shareView) export() nfsExport {
	return nfsExport{ID: string(s.ID), Path: s.Path, ReadOnly: s.Spec.ReadOnly, Clients: s.Spec.NFS.Clients, Open: s.Spec.OpenFiles}
}

// uses reports whether any share is reached over a protocol, which is when
// its software is installed and runs.
func (w world) uses(protocol func(Protocols) bool) bool {
	return slices.ContainsFunc(w.Shares, func(s shareView) bool { return protocol(s.Spec.Protocols) })
}

func smb(p Protocols) bool    { return p.SMB }
func nfs(p Protocols) bool    { return p.NFS }
func webdav(p Protocols) bool { return p.WebDAV }

// share returns a share of the world by its ID.
func (w world) share(id store.ID) (shareView, bool) {
	i := slices.IndexFunc(w.Shares, func(s shareView) bool { return s.ID == id })
	if i < 0 {
		return shareView{}, false
	}
	return w.Shares[i], true
}

// membersOf lists the names of a share group's members who may sign in,
// sorted.
func (w world) membersOf(group store.ID) []string {
	var out []string
	for id, u := range w.Users {
		if w.signsIn(id) && slices.Contains(u.Groups, group) {
			out = append(out, u.Name)
		}
	}
	slices.Sort(out)
	return out
}
