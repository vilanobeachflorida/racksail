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
	ErrShareNameTaken = i18n.Define("shares.name_taken", http.StatusConflict, "There is already a share called {value}.")
	ErrUserNameTaken  = i18n.Define("shares.user_taken", http.StatusConflict, "There is already a share user called {value}.")
	ErrGroupNameTaken = i18n.Define("shares.group_taken", http.StatusConflict, "There is already a share group called {value}.")
	ErrNoSnapshots    = i18n.Define("shares.no_snapshots", http.StatusConflict, "{share}'s pool can't take snapshots, so the share has none.")
)

// Action names.
const (
	actionSnapshot     = "snapshot"
	actionEmptyRecycle = "empty_recycle_bin"
)

// SnapshotOutput names the snapshot an action took.
type SnapshotOutput struct {
	Name string `json:"name" doc:"The snapshot, named by when it was taken" example:"@GMT-2026.10.20-05.30.00"`
}

// EmptyRecycleInput says what to empty from a recycle bin.
type EmptyRecycleInput struct {
	// OlderThanDays keeps what was deleted recently; zero empties it all.
	OlderThanDays int `json:"olderThanDays,omitempty" minimum:"0" maximum:"3650" doc:"Remove only files deleted at least this many days ago; everything when left out"`
}

// EmptyRecycleOutput says what emptying removed.
type EmptyRecycleOutput struct {
	Files int   `json:"files" doc:"How many files were removed"`
	Bytes int64 `json:"bytes" doc:"The space freed, in bytes"`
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
	Path      string   `json:"path,omitempty" doc:"Where the share's data is on the server"`
	UsedBytes int64    `json:"usedBytes,omitempty" doc:"What the share's data takes, in bytes"`
	// SMB, NFS and WebDAV are where clients reach the share.
	SMB       string         `json:"smb,omitempty" doc:"The share's SMB address" example:"\\\\nas\\Media"`
	NFS       string         `json:"nfs,omitempty" doc:"What NFS clients mount" example:"nas:/mnt/racksail/tank/shares/share_01k7/data"`
	WebDAV    string         `json:"webdav,omitempty" doc:"The share's WebDAV address" example:"https://nas.example.com/dav/Media/"`
	Snapshots []SnapshotInfo `json:"snapshots,omitempty" doc:"The share's snapshots, newest first"`
	// RecycleBytes is what the recycle bin holds.
	RecycleBytes int64 `json:"recycleBytes,omitempty" doc:"What the recycle bin holds, in bytes"`
}

// UserStatus is what the module found a share user to be.
type UserStatus struct {
	store.Status
	// UnixUser is the Linux user the share user's files belong to.
	UnixUser string `json:"unixUser,omitempty" doc:"The Linux user the share user's files belong to"`
	UID      int    `json:"uid,omitempty" doc:"Its user ID, which NFS clients see"`
	// PasswordSet is the password reference last given to Samba, so a new
	// password is set once.
	PasswordSet string `json:"passwordSet,omitempty" doc:"The version of the password Samba has"`
}

// GroupStatus is what the module found a share group to be.
type GroupStatus struct {
	store.Status
	UnixGroup string `json:"unixGroup,omitempty" doc:"The Linux group of the share group"`
	GID       int    `json:"gid,omitempty" doc:"Its group ID, which NFS clients see"`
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
		{Name: actionSnapshot, Title: "Take a snapshot", Summary: "Take a snapshot of the share now", Past: "snapshotted",
			Description: "Takes a read-only snapshot of the share's data now, as its schedule would. Windows lists it among the " +
				"previous versions of the share's files and folders.",
			Risk: store.RiskLow, Output: SnapshotOutput{}},
		{Name: actionEmptyRecycle, Title: "Empty the recycle bin", Summary: "Remove the files in the share's recycle bin", Past: "recycle_bin_emptied",
			Description: "Removes the files deleted over SMB that the share's recycle bin keeps, all of them or those deleted a while ago. They can't be brought back.",
			Risk:        store.RiskHigh, Input: EmptyRecycleInput{}, Output: EmptyRecycleOutput{}, Destructive: true},
	},
	UI: store.UIHints{
		Icon: "folder-tree", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.protocols", Format: "badge"}, {Field: "status.usedBytes", Format: "bytes"},
			{Field: "spec.quotaBytes", Format: "bytes"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":                 {Order: 0},
			"description":          {Order: 1},
			"pool":                 {Widget: "resource", Kind: "storage.pool", CreateOnly: true},
			"quotaBytes":           {Widget: "size"},
			"access.user":          {Widget: "resource", Kind: "shares.user"},
			"access.group":         {Widget: "resource", Kind: "shares.group"},
			"timeMachine.maxBytes": {Widget: "size", Advanced: true},
			"nfs":                  {Advanced: true},
		},
	},
}).WithDefaults(defaultShare).WithValidator(validateShare)

// User is shares.user.
var User = store.Define[UserSpec, UserStatus](store.KindInfo{
	Name: "shares.user", Prefix: "shuser", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Share user", Plural: "users",
	Description: "Someone who signs in to shares over SMB and WebDAV with a name and password of their own. Share users " +
		"aren't people who sign in to the panel; each is a Linux user without a shell or home, so their files keep their owner.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, Conflict: ErrUserNameTaken},
		{Name: "group", Path: "groups"},
	},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "user", TitleField: "name", SubtitleField: "fullName",
		Columns: []store.Column{{Field: "spec.fullName"}, {Field: "spec.groups"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name":     {Order: 0, CreateOnly: true},
			"password": {Sensitive: true, Widget: "password"},
			"groups":   {Widget: "resource", Kind: "shares.group"},
		},
	},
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
	for i, g := range obj.Spec.Access {
		switch {
		case g.User != "" && g.User.Valid() && g.User.Prefix() != User.Info().Prefix:
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.access[%d].user", i), i18n.ErrBadValue, "reason", "it isn't a share user's ID"))
		case g.Group != "" && g.Group.Valid() && g.Group.Prefix() != Group.Info().Prefix:
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.access[%d].group", i), i18n.ErrBadValue, "reason", "it isn't a share group's ID"))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func validateUser(ctx context.Context, obj, old *store.Object[UserSpec, UserStatus]) error {
	fields := checkUser(obj.Spec)
	if old != nil && old.Spec.Name != obj.Spec.Name {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
	}
	if old == nil && obj.Spec.Password == "" {
		fields = append(fields, i18n.Field("spec.password", i18n.ErrRequired))
	}
	for i, g := range obj.Spec.Groups {
		if g.Valid() && g.Prefix() != Group.Info().Prefix {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.groups[%d]", i), i18n.ErrBadValue, "reason", "it isn't a share group's ID"))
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
