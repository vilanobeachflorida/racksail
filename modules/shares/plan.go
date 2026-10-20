package shares

import (
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// world is what the module's shared files are rendered from: every share,
// share user and share group as the change set being planned leaves them.
// smb.conf, the username map and the exports file each hold all of them,
// so any one resource's plan renders them whole.
type world struct {
	Workgroup    string
	ServerString string
	Shares       []shareView
	Users        map[store.ID]UserSpec
	Groups       map[store.ID]GroupSpec
}

// shareView is a share with where its data is.
type shareView struct {
	ID   store.ID
	Spec ShareSpec
	// Path is its volume's directory; empty until the storage module
	// made the volume, which keeps the share out of the files.
	Path string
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

// samba is smb.conf's configuration for the world.
func (w world) samba() sambaConfig {
	c := sambaConfig{Global: sambaGlobal{Workgroup: w.Workgroup, ServerString: w.ServerString}}
	for _, s := range w.Shares {
		spec := s.Spec
		if !spec.Protocols.SMB || s.Path == "" {
			continue
		}
		share := sambaShare{
			Name: spec.Name, Comment: spec.Description, Path: s.Path,
			ReadOnly: spec.ReadOnly, Hidden: spec.Hidden, Guest: spec.guest(),
			Recycle: spec.RecycleBin.Enabled,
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
			share.SnapDir = snapshotDir(s.Path)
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

// exports are the world's NFS exports.
func (w world) exports() []nfsExport {
	var out []nfsExport
	for _, s := range w.Shares {
		if !s.Spec.Protocols.NFS || s.Path == "" || len(s.Spec.NFS.Clients) == 0 {
			continue
		}
		out = append(out, nfsExport{ID: string(s.ID), Path: s.Path, ReadOnly: s.Spec.ReadOnly, Clients: s.Spec.NFS.Clients})
	}
	return out
}

// needsSamba reports whether any share is reached over SMB, which is when
// Samba is installed and runs.
func (w world) needsSamba() bool {
	return slices.ContainsFunc(w.Shares, func(s shareView) bool { return s.Spec.Protocols.SMB })
}

// needsNFS reports whether any share is reached over NFS.
func (w world) needsNFS() bool {
	return slices.ContainsFunc(w.Shares, func(s shareView) bool { return s.Spec.Protocols.NFS })
}
