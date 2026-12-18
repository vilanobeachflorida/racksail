package shares

import (
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Guest access to a share.
const (
	GuestOff   = "off"
	GuestRead  = "read"
	GuestWrite = "write"
)

// Access levels a grant gives.
const (
	AccessRead  = "read"
	AccessWrite = "write"
)

// How NFS clients' users map to the shares' own anonymous user, which
// belongs to the group every share's files do.
const (
	SquashRoot = "root"
	SquashAll  = "all"
	SquashNone = "none"
)

// How often a share's snapshots are taken.
const (
	ScheduleHourly = "hourly"
	ScheduleDaily  = "daily"
	ScheduleWeekly = "weekly"
)

// Protocols say how a share is reached.
type Protocols struct {
	SMB    bool `json:"smb,omitempty" doc:"Share it over SMB, for Windows, macOS, Linux and phones"`
	NFS    bool `json:"nfs,omitempty" doc:"Share it over NFS, for Linux and other Unix machines on the network"`
	WebDAV bool `json:"webdav,omitempty" doc:"Share it over WebDAV through the edge, with HTTPS and a share user's sign-in"`
}

// Grant gives a share user, or every member of a share group, access to a
// share.
type Grant struct {
	User   store.ID `json:"user,omitempty" doc:"A share user"`
	Group  store.ID `json:"group,omitempty" doc:"A share group, whose members all get the access"`
	Access string   `json:"access" enum:"read,write" doc:"Whether they may only read files or also change them"`
}

// TimeMachine makes a share a backup destination for Macs.
type TimeMachine struct {
	Enabled bool `json:"enabled,omitempty" doc:"Offer the share to Macs as a Time Machine destination"`
	// MaxBytes keeps backups from filling the share; Time Machine thins
	// out old backups as it nears it.
	MaxBytes int64 `json:"maxBytes,omitempty" minimum:"0" doc:"The most the backups may take, in bytes; the share's quota when left out"`
}

// RecycleBin keeps deleted files for a while.
type RecycleBin struct {
	Enabled bool `json:"enabled,omitempty" doc:"Move files deleted over SMB to the share's recycle bin instead of deleting them"`
	// KeepDays is how long deleted files stay; zero keeps them until
	// someone empties the bin.
	KeepDays int `json:"keepDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days deleted files are kept; until the bin is emptied when 0"`
}

// Snapshots takes read-only snapshots of a share on a schedule, which
// Windows Explorer shows as previous versions.
type Snapshots struct {
	Enabled  bool   `json:"enabled,omitempty" doc:"Take snapshots of the share on a schedule, shown in Windows as previous versions"`
	Schedule string `json:"schedule,omitempty" enum:"hourly,daily,weekly" doc:"How often a snapshot is taken; daily when left out"`
	Keep     int    `json:"keep,omitempty" minimum:"0" maximum:"1000" doc:"How many snapshots are kept, newest first; 14 when 0"`
}

// NFSClient is a machine or network allowed to mount a share over NFS.
type NFSClient struct {
	Network  string `json:"network" maxLength:"64" doc:"An address or network allowed to mount the share" example:"192.168.1.0/24"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Let these clients only read"`
	Squash   string `json:"squash,omitempty" enum:"root,all,none" doc:"Whose users act as the shares' anonymous user: everyone's (the default), only root's, or no one's"`
}

// NFSSettings are a share's NFS settings.
type NFSSettings struct {
	Clients []NFSClient `json:"clients,omitempty" maxItems:"64" doc:"Who may mount the share over NFS"`
}

// ShareSpec is a share's desired state.
type ShareSpec struct {
	Name        string    `json:"name" pattern:"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$" doc:"The share's name, as computers on the network see it" example:"Media"`
	Description string    `json:"description,omitempty" maxLength:"200" doc:"What the share holds, shown next to its name"`
	Pool        store.ID  `json:"pool,omitempty" doc:"The storage pool the share's data is kept in; the default pool when left out"`
	QuotaBytes  int64     `json:"quotaBytes,omitempty" minimum:"0" doc:"The most the share may hold, in bytes; no limit when left out"`
	Protocols   Protocols `json:"protocols" doc:"How the share is reached"`
	ReadOnly    bool      `json:"readOnly,omitempty" doc:"Let nobody change the share's files over the network, whatever their access"`
	Hidden      bool      `json:"hidden,omitempty" doc:"Leave the share out of the list computers browse; it can still be opened by name"`
	Guest       string    `json:"guest,omitempty" enum:"off,read,write" doc:"What people without a share user may do: nothing (the default), read, or read and write"`
	Access      []Grant   `json:"access,omitempty" maxItems:"200" doc:"Which share users and groups may read or change the share"`
	// TimeMachine, RecycleBin and Snapshots are values rather than
	// pointers so forms always show their switches.
	TimeMachine TimeMachine `json:"timeMachine,omitempty" doc:"Time Machine backups of Macs into the share"`
	RecycleBin  RecycleBin  `json:"recycleBin,omitempty" doc:"Keeping files deleted over SMB for a while"`
	Snapshots   Snapshots   `json:"snapshots,omitempty" doc:"Snapshots of the share, shown in Windows as previous versions"`
	NFS         NFSSettings `json:"nfs,omitempty" doc:"Who may mount the share over NFS"`
	// OpenFiles leaves the share's files to everything that runs on the
	// server, whichever user it runs as, as Unraid does, so the apps that
	// came from an Unraid server along with the share go on using them.
	// Files taken in place keep their owners and permissions, and new ones
	// belong to the group users, which has the same ID on both.
	OpenFiles bool `json:"openFiles,omitempty" doc:"Whether everything that runs on this server may read and change the share's files, whichever user it runs as, as on an Unraid server, so apps that came from one go on using them: files taken in place keep their owners, and new ones belong to the group users. Who reaches the share over the network stays as its access says. Set when the share is made, and only for the server's own"`
	// Existing is a folder already on the pool, such as one at the top of
	// disks taken in from an old server, that becomes the share's data
	// where it is. Nothing is copied or moved, and nothing about the
	// folder or its files changes, then or once the pool is writable,
	// which is why it needs OpenFiles: the files keep their owners, as
	// those of a share a migration takes in place do.
	Existing string `json:"existing,omitempty" maxLength:"4096" doc:"A folder already on the share's pool, such as one at the top of disks taken in from another server, that becomes the share's data where it is, without copying or moving anything. Its files keep their owners, so it needs openFiles, and it has no quota or snapshots. On a pool that is read-only the share is read-only too until the pool is writable. Set when the share is made, and only for the server's own" example:"/mnt/racksail/media/Movies"`
}

// UserSpec is a share user's desired state: someone who signs in to
// shares over SMB and WebDAV.
type UserSpec struct {
	Name     string `json:"name" pattern:"^[a-z][a-z0-9._-]{0,16}$" doc:"The name the user signs in to shares with" example:"alice"`
	FullName string `json:"fullName,omitempty" maxLength:"100" doc:"The person's name, for lists"`
	// Password is a reference to one of the user's secrets.
	Password string     `json:"password,omitempty" doc:"The password the user signs in to shares with"`
	Groups   []store.ID `json:"groups,omitempty" maxItems:"64" doc:"The share groups the user is a member of"`
	Disabled bool       `json:"disabled,omitempty" doc:"Keep the user from signing in, without removing them"`
}

// GroupSpec is a share group's desired state: people given access to
// shares together.
type GroupSpec struct {
	Name        string `json:"name" pattern:"^[a-z][a-z0-9._-]{0,16}$" doc:"The group's name" example:"family"`
	Description string `json:"description,omitempty" maxLength:"200" doc:"Who the group is for"`
}

var (
	shareNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	userNamePattern  = lazyregexp.New(`^[a-z][a-z0-9._-]{0,16}$`)
	groupNamePattern = lazyregexp.New(`^[a-z][a-z0-9._-]{0,16}$`)
)

// reservedShareNames are section names smb.conf gives a meaning of its own,
// and the special shares Windows keeps.
var reservedShareNames = []string{"global", "homes", "printers", "print$", "ipc$", "admin$"}

// reservedUserNames can't sign in to shares: Samba gives them a meaning of
// their own, or they are the guest's.
var reservedUserNames = []string{"root", "nobody", "guest", "admin", "administrator"}

// schedule returns the share's snapshot schedule with its default.
func (s Snapshots) schedule() string {
	if s.Schedule == "" {
		return ScheduleDaily
	}
	return s.Schedule
}

// keep returns how many snapshots the share keeps, with its default.
func (s Snapshots) keep() int {
	if s.Keep <= 0 {
		return 14
	}
	return s.Keep
}

// guest returns the share's guest access with its default.
func (s ShareSpec) guest() string {
	if s.Guest == "" {
		return GuestOff
	}
	return s.Guest
}

// squash returns the client's squash setting with its default: every
// user of the client acts as the shares' anonymous user, which reaches the
// share's files through their group, since NFS clients' own user IDs mean
// nothing on the server.
func (c NFSClient) squash() string {
	if c.Squash == "" {
		return SquashAll
	}
	return c.Squash
}

// checkShare checks a share's spec on its own; what it refers to is
// checked against the store by the kind's validator.
func checkShare(s ShareSpec) []i18n.FieldError {
	var fields []i18n.FieldError
	bad := func(path, reason string, args ...any) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", fmt.Sprintf(reason, args...)))
	}
	switch {
	case !shareNamePattern.MatchString(s.Name):
		bad("name", "use up to 64 letters, digits, dots, dashes and underscores, starting with a letter or digit")
	case slices.Contains(reservedShareNames, strings.ToLower(s.Name)):
		bad("name", "%s is a name SMB keeps for itself", s.Name)
	}
	switch {
	case strings.ContainsAny(s.Description, "\r\n\x00"):
		bad("description", "keep it to one line")
	case strings.HasSuffix(strings.TrimSpace(s.Description), `\`):
		// smb.conf would read the next setting as part of the description.
		bad("description", "end it with something other than a backslash")
	}
	if s.QuotaBytes < 0 {
		bad("quotaBytes", "use 0 for no limit, or a size")
	}
	p := s.Protocols
	if !p.SMB && !p.NFS && !p.WebDAV {
		bad("protocols", "turn on SMB, NFS or WebDAV")
	}
	switch s.guest() {
	case GuestOff:
	case GuestRead, GuestWrite:
		if !p.SMB && !p.WebDAV {
			bad("guest", "guests reach shares over SMB or WebDAV")
		}
		if s.Guest == GuestWrite && s.ReadOnly {
			bad("guest", "a read-only share can't let guests write")
		}
	default:
		bad("guest", "use off, read or write")
	}
	seen := map[store.ID]bool{}
	for i, g := range s.Access {
		at := fmt.Sprintf("access[%d]", i)
		who := g.User
		switch {
		case g.User != "" && g.Group != "":
			bad(at, "name a user or a group, not both")
			continue
		case g.User == "" && g.Group == "":
			bad(at, "name a user or a group")
			continue
		case g.Group != "":
			who = g.Group
		}
		if !who.Valid() {
			bad(at, "%s isn't a share user's or group's ID", who)
			continue
		}
		if seen[who] {
			bad(at, "%s is listed twice", who)
		}
		seen[who] = true
		if g.Access != AccessRead && g.Access != AccessWrite {
			bad(at+".access", "use read or write")
		}
	}
	if tm := s.TimeMachine; tm.Enabled {
		switch {
		case !p.SMB:
			bad("timeMachine.enabled", "Macs back up over SMB, so turn SMB on")
		case s.ReadOnly:
			bad("timeMachine.enabled", "Time Machine can't back up to a read-only share")
		case s.guest() != GuestOff:
			bad("timeMachine.enabled", "Time Machine needs a share user's sign-in, so turn guest access off")
		}
		if tm.MaxBytes < 0 {
			bad("timeMachine.maxBytes", "use 0 for the share's quota, or a size")
		}
		if tm.MaxBytes > 0 && s.QuotaBytes > 0 && tm.MaxBytes > s.QuotaBytes {
			bad("timeMachine.maxBytes", "it can't be more than the share's quota")
		}
	} else if tm.MaxBytes != 0 {
		bad("timeMachine.maxBytes", "turn Time Machine on to cap its backups")
	}
	if rb := s.RecycleBin; rb.Enabled && !p.SMB {
		bad("recycleBin.enabled", "the recycle bin keeps files deleted over SMB, so turn SMB on")
	} else if rb.KeepDays < 0 || rb.KeepDays > 3650 {
		bad("recycleBin.keepDays", "use 0 to 3650 days")
	}
	if sn := s.Snapshots; sn.Enabled || sn.Schedule != "" || sn.Keep != 0 {
		switch sn.Schedule {
		case "", ScheduleHourly, ScheduleDaily, ScheduleWeekly:
		default:
			bad("snapshots.schedule", "use hourly, daily or weekly")
		}
		if sn.Keep < 0 || sn.Keep > 1000 {
			bad("snapshots.keep", "keep 1 to 1000 snapshots")
		}
	}
	if s.Existing != "" {
		if reason := checkExisting(s); reason != "" {
			bad("existing", "%s", reason)
		}
		if s.QuotaBytes > 0 {
			bad("quotaBytes", "a folder shared where it is has no quota, so leave it out")
		}
	}
	if len(s.NFS.Clients) > 0 && !p.NFS {
		bad("nfs.clients", "turn NFS on to let clients mount the share")
	}
	if p.NFS && len(s.NFS.Clients) == 0 {
		bad("nfs.clients", "name the addresses or networks that may mount the share")
	}
	networks := map[string]bool{}
	for i, c := range s.NFS.Clients {
		at := fmt.Sprintf("nfs.clients[%d]", i)
		network, err := parseNetwork(c.Network)
		if err != nil {
			bad(at+".network", "%v", err)
			continue
		}
		if networks[network] {
			bad(at+".network", "%s is listed twice", c.Network)
		}
		networks[network] = true
		switch c.squash() {
		case SquashRoot, SquashAll, SquashNone:
		default:
			bad(at+".squash", "use root, all or none")
		}
	}
	return fields
}

// checkExisting says what is wrong with the folder a share is made of
// where it is, as far as the spec alone tells: the share's pool checks
// that the folder is one of its own. The path goes into smb.conf, the
// WebDAV server's configuration and /etc/exports as it is, so it has none
// of the characters those would read as something else, and Samba would
// lose a space it ends with.
func checkExisting(s ShareSpec) string {
	p := s.Existing
	switch {
	case s.Pool == "":
		return "name the pool the folder is on too"
	case !s.OpenFiles:
		return "a folder shared where it is keeps its files' owners, so turn openFiles on too"
	case !path.IsAbs(p) || path.Clean(p) != p || !strings.HasPrefix(p, system.DataDisksDir+"/"):
		return fmt.Sprintf("name the folder by its whole path, such as %s/media/Movies", system.DataDisksDir)
	case !utf8.ValidString(p) || strings.ContainsRune(p, utf8.RuneError):
		// A name that isn't UTF-8 reaches the panel with U+FFFD in place of
		// what it can't show, which names no folder there is.
		return "the folder's name isn't valid UTF-8, so rename it first"
	case strings.ContainsFunc(p, unicode.IsControl):
		return "the folder's path has a control character, such as a line break"
	case strings.ContainsAny(p, `%\"`):
		return `Samba and the WebDAV server can't serve a folder whose path has %, \ or "; rename it first`
	case strings.TrimRightFunc(p, unicode.IsSpace) != p:
		return "Samba can't serve a folder whose name ends with a space; rename it first"
	}
	return ""
}

// parseNetwork reads an NFS client's address or network into its
// canonical form, which is what /etc/exports gets.
func parseNetwork(s string) (string, error) {
	if s == "" {
		return "", fmt.Errorf("name an address or a network such as 192.168.1.0/24")
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return "", fmt.Errorf("%s isn't a network such as 192.168.1.0/24", s)
		}
		if p.Masked() != p {
			return "", fmt.Errorf("%s has host bits set; the network is %s", s, p.Masked())
		}
		return p.String(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return "", fmt.Errorf("%s isn't an address such as 192.168.1.20", s)
	}
	return a.String(), nil
}

// checkUser checks a share user's spec on its own.
func checkUser(u UserSpec) []i18n.FieldError {
	var fields []i18n.FieldError
	bad := func(path, reason string, args ...any) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", fmt.Sprintf(reason, args...)))
	}
	switch {
	case !userNamePattern.MatchString(u.Name):
		bad("name", "use up to 17 lowercase letters, digits, dots, dashes and underscores, starting with a letter")
	case slices.Contains(reservedUserNames, u.Name):
		bad("name", "%s is a name shares keep for themselves", u.Name)
	}
	if strings.ContainsAny(u.FullName, "\r\n:") {
		bad("fullName", "keep it to one line without colons")
	}
	seen := map[store.ID]bool{}
	for i, g := range u.Groups {
		at := fmt.Sprintf("groups[%d]", i)
		if !g.Valid() {
			bad(at, "%s isn't a share group's ID", g)
			continue
		}
		if seen[g] {
			bad(at, "%s is listed twice", g)
		}
		seen[g] = true
	}
	return fields
}

// checkGroup checks a share group's spec on its own.
func checkGroup(g GroupSpec) []i18n.FieldError {
	var fields []i18n.FieldError
	if !groupNamePattern.MatchString(g.Name) {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason",
			"use up to 17 lowercase letters, digits, dots, dashes and underscores, starting with a letter"))
	}
	if strings.ContainsAny(g.Description, "\r\n") {
		fields = append(fields, i18n.Field("spec.description", i18n.ErrBadValue, "reason", "keep it to one line"))
	}
	return fields
}
