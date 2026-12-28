package shares

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Errors the module answers with.
var (
	ErrShareNameTaken    = i18n.Define("shares.name_taken", http.StatusConflict, "There is already a share called {value}.")
	ErrUserNameTaken     = i18n.Define("shares.user_taken", http.StatusConflict, "There is already a share user called {value}.")
	ErrGroupNameTaken    = i18n.Define("shares.group_taken", http.StatusConflict, "There is already a share group called {value}.")
	ErrNoSnapshots       = i18n.Define("shares.no_snapshots", http.StatusConflict, "{share}'s pool can't take snapshots, so the share has none. Snapshots need a Btrfs or ZFS pool, or an mdadm array formatted with Btrfs.")
	ErrSnapshotsInPlace  = i18n.Define("shares.snapshots_in_place", http.StatusConflict, "{share} keeps its files in a folder taken in place from another server, which can't take snapshots. Copy them into a new share to have snapshots.")
	ErrSnapshotsReadOnly = i18n.Define("shares.snapshots_read_only", http.StatusConflict, "{share}'s pool {pool} is read-only, so the share can't take snapshots until someone makes the pool writable.")
	ErrBadPassword       = i18n.Define("shares.bad_password", http.StatusUnprocessableEntity, "Use a password of 8 characters to 72 bytes, on one line.")
	ErrNoQuotas          = i18n.Define("shares.no_quotas", http.StatusConflict, "The pool {pool} can't give a share a quota. Leave the quota out, or choose a pool that keeps quotas.")
	ErrNoPool            = i18n.Define("shares.no_pool", http.StatusConflict, "There is no storage pool to keep shares in yet. Make one on the storage screen first.")
	ErrPoolReadOnly      = i18n.Define("shares.pool_read_only", http.StatusConflict, "The pool {pool} is read-only until someone makes it writable, so shares can't be made in it.")
	ErrStaysReadOnly     = i18n.Define("shares.stays_read_only", http.StatusConflict, "{share} keeps its files on the pool {pool}, which is read-only until someone makes it writable, so the share stays read-only until then.")
	ErrNoVolume          = i18n.Define("shares.no_volume", http.StatusConflict, "{share} has no volume yet. Wait until the storage module made it, and try again.")
	ErrForeignMember     = i18n.Define("shares.foreign_member", http.StatusUnprocessableEntity, "{name} belongs to someone else, so it can't be given access here. Choose share users and groups of the share's own owner.")
	ErrNFSAccount        = i18n.Define("shares.nfs_account", http.StatusUnprocessableEntity, "NFS trusts whole machines rather than people, so only the server's own shares are reached over it. Use SMB or WebDAV for an account's shares.")
	ErrNoSnapshotsLeft   = i18n.Define("shares.no_snapshots_left", http.StatusConflict, "{share} has no snapshots to remove.")
	ErrNotASnapshot      = i18n.Define("shares.not_a_snapshot", http.StatusUnprocessableEntity, "{name} isn't the name of a snapshot the share took, such as GMT-2026.10.20-05.30.00.")
	ErrNotAnnounced      = i18n.Define("shares.not_announced", http.StatusServiceUnavailable, "The share works, but {to, select, macs {Macs} other {Windows computers}} may not list the server, since Racksail couldn't set up announcing it to them. It tries again by itself. {reason}")
	ErrAnnouncedToNobody = i18n.Define("shares.announced_to_nobody", http.StatusServiceUnavailable, "The share works, but Macs and Windows computers may not list the server, since Racksail couldn't set up announcing it to them. It tries again by itself. For Macs: {macs} For Windows: {windows}")
)

// Action names.
const (
	actionSnapshot        = "snapshot"
	actionEmptyRecycle    = "empty_recycle_bin"
	actionDeleteSnapshots = "delete_snapshots"
	actionUnlock          = "unlock"
)

// DeleteSnapshotsInput names the snapshots of a share to remove.
type DeleteSnapshotsInput struct {
	// Names are snapshots the share took; every one it has when empty.
	Names []string `json:"names,omitempty" maxItems:"1000" doc:"The snapshots to remove, by name; all of the share's when left out"`
}

// SnapshotOutput names the snapshot an action took.
type SnapshotOutput struct {
	Name string `json:"name" doc:"The snapshot, named by when it was taken" example:"GMT-2026.10.20-05.30.00"`
}

// EmptyRecycleInput says what to empty from a recycle bin.
type EmptyRecycleInput struct {
	// OlderThanDays keeps what was deleted recently; zero empties it all.
	OlderThanDays int `json:"olderThanDays,omitempty" minimum:"0" maximum:"3650" doc:"Remove only files deleted at least this many days ago; everything when left out"`
}

// SnapshotInfo is a snapshot of a share.
type SnapshotInfo struct {
	Name  string    `json:"name" doc:"The snapshot's name, as Windows' previous versions list it"`
	Taken time.Time `json:"taken" doc:"When it was taken"`
}

// ShareStatus is what the module found a share to be.
type ShareStatus struct {
	store.Status
	Volume    store.ID `json:"volume,omitempty" doc:"The storage volume that holds the share's data"`
	Pool      store.ID `json:"pool,omitempty" doc:"The storage pool the share's volume is in"`
	Path      string   `json:"path,omitempty" doc:"Where the share's data is on the server"`
	UsedBytes int64    `json:"usedBytes,omitempty" doc:"What the share's data takes, in bytes, as the storage module last measured it"`
	// SnapshotsBy and Dataset say how the share's volume takes snapshots,
	// as the storage module says: a Btrfs subvolume's beside it, or a ZFS
	// dataset's own. A folder taken in place takes none.
	SnapshotsBy string `json:"snapshotsBy,omitempty" enum:"btrfs,zfs" doc:"How the share's volume takes snapshots: as a Btrfs subvolume or a ZFS dataset; none when left out"`
	Dataset     string `json:"dataset,omitempty" doc:"The ZFS dataset that holds the share's data, on a ZFS pool"`
	// SMB, NFS and WebDAV are where clients reach the share.
	SMB    string `json:"smb,omitempty" doc:"The share's SMB address" example:"\\\\nas\\Media"`
	NFS    string `json:"nfs,omitempty" doc:"What NFS clients mount" example:"nas:/mnt/racksail/tank/shares/share_01k7/data"`
	WebDAV string `json:"webdav,omitempty" doc:"The share's WebDAV address" example:"https://webdav-0a1b2c3d.nas.example.com/Media/"`
	// WebDAVPort is there in place of an address while the server has no
	// full name to give WebDAV one under.
	WebDAVPort int            `json:"webdavPort,omitempty" doc:"The port of the server WebDAV clients reach the share at when there is no host name for it: https:// with any name or address the server is reached at, this port, and the share's name as the path" example:"62000"`
	Snapshots  []SnapshotInfo `json:"snapshots,omitempty" doc:"The share's snapshots, newest first"`
	// NFSGroupID is the ID of the group the share's files belong to. The
	// users of an NFS client who keep their own IDs open the share only
	// as members of a group with that ID on their machine.
	NFSGroupID int `json:"nfsGroupId,omitempty" doc:"The ID of the group the share's files belong to, which the users of an NFS client who keep their own IDs need among their groups to open the share; set while the share is exported over NFS" example:"996"`
	// RecycleFiles and RecycleBytes are what the recycle bin holds.
	RecycleFiles int   `json:"recycleFiles,omitempty" doc:"How many files the recycle bin holds"`
	RecycleBytes int64 `json:"recycleBytes,omitempty" doc:"What the recycle bin holds, in bytes"`
	// SnapshotError says why the last scheduled snapshot failed.
	SnapshotError string `json:"snapshotError,omitempty" doc:"Why the last scheduled snapshot couldn't be taken"`
	// The housekeeping's own times, so a restart neither repeats nor skips
	// what it does.
	SnapshotTriedAt  time.Time `json:"snapshotTriedAt,omitzero" doc:"When a scheduled snapshot was last tried"`
	RecycleCleanedAt time.Time `json:"recycleCleanedAt,omitzero" doc:"When the recycle bin was last rid of what it had kept long enough"`
	MeasuredAt       time.Time `json:"measuredAt,omitzero" doc:"When what the share takes was last measured"`
	// QuotaWarned is set while the share takes most of its quota, so it is
	// told once.
	QuotaWarned bool `json:"quotaWarned,omitempty" doc:"Whether the share takes most of its quota"`
	// Suspended is set while the hosting module holds back the account
	// the share belongs to.
	Suspended bool `json:"suspended,omitempty" doc:"Whether the account the share belongs to is suspended or terminated, so nobody reaches the share until it is let go"`
}

// UserStatus is what the module found a share user to be.
type UserStatus struct {
	store.Status
	// UnixUser is the Linux user the share user's files belong to.
	UnixUser string `json:"unixUser,omitempty" doc:"The Linux user the share user signs in to Samba as"`
	UID      int    `json:"uid,omitempty" doc:"Its user ID"`
	// PasswordApplied is the password reference last given to Samba and
	// the WebDAV server, so a new password is set once.
	PasswordApplied string `json:"passwordApplied,omitempty" doc:"The version of the password Samba and the WebDAV server have"`
	// LockedUntil is when the lockout that keeps the user out of WebDAV
	// after too many wrong passwords ends. Samba keeps its own lockouts,
	// which end on their own.
	LockedUntil time.Time `json:"lockedUntil,omitzero" doc:"When the lockout that keeps the user from signing in over WebDAV after too many wrong passwords ends; empty while there is none"`
	// Suspended is set while the hosting module holds back the account
	// the user belongs to.
	Suspended bool `json:"suspended,omitempty" doc:"Whether the account the user belongs to is suspended or terminated, so they can't sign in until it is let go"`
}

// GroupStatus is what the module found a share group to be.
type GroupStatus struct {
	store.Status
	UnixGroup string `json:"unixGroup,omitempty" doc:"The Linux group of the share group"`
	GID       int    `json:"gid,omitempty" doc:"Its group ID"`
	Members   int    `json:"members,omitempty" doc:"How many share users are in it"`
}

// Share is shares.share.
var Share = store.Define[ShareSpec, ShareStatus](store.KindInfo{
	Name: "shares.share", Prefix: "share", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Share", Plural: "shares",
	Description: "A folder shared over the network: over SMB for Windows, macOS, Linux and phones, over NFS for Unix machines, " +
		"and over WebDAV through the edge with HTTPS. Its data is a volume in a storage pool with its own quota. Share users " +
		"and groups are given read or write access; guests can be let in; a share can be a Time Machine destination, keep " +
		"deleted files in a recycle bin and take snapshots that Windows shows as previous versions.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, Fold: true, Conflict: ErrShareNameTaken},
		{Name: "user", Path: "access.user"},
		{Name: "group", Path: "access.group"},
		{Name: "pool", Path: "pool"},
	},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskCritical},
	Actions: []store.Action{
		{Name: actionSnapshot, Title: "Take a snapshot", ChangeTitle: "Take a snapshot of a share", Summary: "Take a snapshot of the share now", Past: "snapshotted",
			Description: "Takes a read-only snapshot of the share's data now, as its schedule would, and removes the oldest past how " +
				"many the share keeps. Windows lists it among the previous versions of the share's files and folders.",
			Risk: store.RiskLow, Output: SnapshotOutput{}},
		{Name: actionEmptyRecycle, Title: "Empty the recycle bin", ChangeTitle: "Empty a share's recycle bin", Summary: "Remove the files in the share's recycle bin", Past: "recycle_bin_emptied",
			Description: "Removes the files deleted over SMB that the share's recycle bin keeps, all of them or those deleted a while ago. They can't be brought back.",
			Risk:        store.RiskHigh, Input: EmptyRecycleInput{}, Destructive: true},
		{Name: actionDeleteSnapshots, Title: "Remove snapshots", ChangeTitle: "Remove a share's snapshots", Summary: "Remove the share's snapshots", Past: "snapshots_deleted",
			Description: "Removes snapshots of the share for good, all of them or those named, and frees the space they take, as once its " +
				"snapshots are turned off. Windows no longer lists them among previous versions.",
			Risk: store.RiskHigh, Input: DeleteSnapshotsInput{}, Destructive: true},
	},
	UI: store.UIHints{
		Icon: "folder-tree", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.protocols", Format: "badge"}, {Field: "status.usedBytes", Format: "bytes"},
			{Field: "spec.quotaBytes", Format: "bytes"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":                 {Order: 0},
			"description":          {Order: 1},
			"pool":                 {CreateOnly: true},
			"quotaBytes":           {Widget: "size"},
			"access.user":          {Widget: "resource", Kind: "shares.user"},
			"access.group":         {Widget: "resource", Kind: "shares.group"},
			"timeMachine.maxBytes": {Widget: "size", Advanced: true},
			"nfs":                  {Advanced: true},
			"openFiles":            {CreateOnly: true, Advanced: true},
			"existing":             {CreateOnly: true, Advanced: true},
		},
	},
}).WithDefaults(defaultShare).WithValidator(validateShare)

// User is shares.user.
var User = store.Define[UserSpec, UserStatus](store.KindInfo{
	Name: "shares.user", Prefix: "shuser", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Share user", Plural: "users",
	Description: "Someone who signs in to shares over SMB and WebDAV with a name and password of their own. Share users " +
		"aren't people who sign in to the panel; each is a Linux user without a shell or home, so they can't sign in to the server any other way.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, Conflict: ErrUserNameTaken},
		{Name: "group", Path: "groups"},
	},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
	Actions: []store.Action{
		{Name: actionUnlock, Title: "Let them sign in again", ChangeTitle: "Let a share user sign in again", Summary: "End the share user's lockout", Past: "unlocked",
			Description: "Lets a share user who was locked out after too many wrong passwords sign in over SMB and WebDAV again at once, " +
				"rather than when the lockout ends.",
			Risk: store.RiskLow},
	},
	UI: store.UIHints{
		Icon: "user", TitleField: "name", SubtitleField: "fullName",
		Columns: []store.Column{{Field: "spec.fullName"}, {Field: "spec.groups"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":     {Order: 0, CreateOnly: true},
			"password": {Sensitive: true, Widget: "password"},
			"groups":   {Widget: "resource", Kind: "shares.group"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateUser)

// Group is shares.group.
var Group = store.Define[GroupSpec, GroupStatus](store.KindInfo{
	Name: "shares.group", Prefix: "shgroup", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Share group", Plural: "groups",
	Description: "Share users given access to shares together, such as a family or a team. A share's access can name a group " +
		"instead of each of its members.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Conflict: ErrGroupNameTaken}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "users", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.description"}, {Field: "status.members"}, {Field: "status.phase", Format: "status"}},
		Fields:  map[string]store.FieldHint{"name": {Order: 0, CreateOnly: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateGroup)

// defaultShare fills in what a new share leaves out: SMB, and guests kept
// out.
func defaultShare(ctx context.Context, obj *store.Object[ShareSpec, ShareStatus]) error {
	s := &obj.Spec
	if !s.Protocols.SMB && !s.Protocols.NFS && !s.Protocols.WebDAV {
		s.Protocols.SMB = true
	}
	if s.Guest == "" {
		s.Guest = GuestOff
	}
	if s.Snapshots.Enabled && s.Snapshots.Schedule == "" {
		s.Snapshots.Schedule = ScheduleDaily
	}
	return nil
}

func validateShare(ctx context.Context, obj, old *store.Object[ShareSpec, ShareStatus]) error {
	fields := checkShare(obj.Spec)
	if old != nil && old.Spec.Pool != obj.Spec.Pool {
		fields = append(fields, i18n.Field("spec.pool", i18n.ErrImmutable))
	}
	switch {
	case old != nil && old.Spec.OpenFiles != obj.Spec.OpenFiles:
		// Its files would have to change hands with it.
		fields = append(fields, i18n.Field("spec.openFiles", i18n.ErrImmutable))
	case obj.Scope.Level == store.ScopeAccount && obj.Spec.OpenFiles:
		fields = append(fields, i18n.Field("spec.openFiles", i18n.ErrBadValue, "reason", "only the server's own shares are open to everything on the server"))
	}
	switch {
	case old != nil && old.Spec.Existing != obj.Spec.Existing:
		// The volume stays where it was made.
		fields = append(fields, i18n.Field("spec.existing", i18n.ErrImmutable))
	case obj.Scope.Level == store.ScopeAccount && obj.Spec.Existing != "":
		fields = append(fields, i18n.Field("spec.existing", i18n.ErrBadValue, "reason", "only the server's own shares are made of folders where they are"))
	}
	if obj.Scope.Level == store.ScopeAccount && obj.Spec.Protocols.NFS {
		fields = append(fields, i18n.Field("spec.protocols", ErrNFSAccount))
	}
	rd, _ := store.ReaderFrom(ctx)
	for i, g := range obj.Spec.Access {
		switch {
		case g.User != "" && g.User.Valid() && g.User.Prefix() != User.Info().Prefix:
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.access[%d].user", i), i18n.ErrBadValue, "reason", "it isn't a share user's ID"))
		case g.Group != "" && g.Group.Valid() && g.Group.Prefix() != Group.Info().Prefix:
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.access[%d].group", i), i18n.ErrBadValue, "reason", "it isn't a share group's ID"))
		case rd != nil:
			if f := checkMember(ctx, rd, obj.Scope, g, fmt.Sprintf("spec.access[%d]", i)); f != nil {
				fields = append(fields, *f)
			}
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// checkMember checks that a grant names a share user or group there is,
// of the share's own owner: an account's shares are its own people's.
func checkMember(ctx context.Context, rd store.Reader, scope store.Scope, g Grant, at string) *i18n.FieldError {
	id, field := g.User, at+".user"
	if g.Group != "" {
		id, field = g.Group, at+".group"
	}
	if id == "" || !id.Valid() {
		return nil
	}
	r, err := rd.Get(ctx, id)
	if err != nil || r.Deleted() {
		f := i18n.Field(field, i18n.ErrNotFound, "what", string(id))
		return &f
	}
	if r.Scope != scope {
		f := i18n.Field(field, ErrForeignMember, "name", string(id))
		return &f
	}
	return nil
}

func validateUser(ctx context.Context, obj, old *store.Object[UserSpec, UserStatus]) error {
	fields := checkUser(obj.Spec)
	if old != nil && old.Spec.Name != obj.Spec.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	if obj.Spec.Password == "" {
		fields = append(fields, i18n.Field("spec.password", i18n.ErrRequired))
	}
	rd, _ := store.ReaderFrom(ctx)
	for i, g := range obj.Spec.Groups {
		switch {
		case g.Valid() && g.Prefix() != Group.Info().Prefix:
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.groups[%d]", i), i18n.ErrBadValue, "reason", "it isn't a share group's ID"))
		case rd != nil:
			if f := checkMember(ctx, rd, obj.Scope, Grant{Group: g}, fmt.Sprintf("spec.groups[%d]", i)); f != nil {
				f.Path = fmt.Sprintf("spec.groups[%d]", i)
				fields = append(fields, *f)
			}
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func validateGroup(ctx context.Context, obj, old *store.Object[GroupSpec, GroupStatus]) error {
	fields := checkGroup(obj.Spec)
	if old != nil && old.Spec.Name != obj.Spec.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}
