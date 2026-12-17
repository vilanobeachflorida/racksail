package shares

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Where the module's files go on the server.
const (
	sambaUserMap = "/etc/samba/racksail-users.map"
	recycleDir   = ".recycle"
)

// sambaAuthAudit has Samba log the sign-ins it refuses, as JSON, for the
// network module's brute-force watchers to ban the addresses that keep
// failing. Its human-readable lines give the user and computer names a
// client sent unquoted, which could pass for another address.
const sambaAuthAudit = "auth_json_audit:2"

// sambaGuestAudit also logs the sessions Samba sets up, for when guests
// are let in: Samba logs a name it doesn't know as a refused sign-in before
// it lets the client in as the guest account, and the watchers only tell a
// guest from a guess by the guest's session that follows.
const sambaGuestAudit = "auth_json_audit:4"

// snapshotDir is where a share's snapshots go: beside its volume rather
// than in it, so they never show up in the share or count against its
// quota, and named after the volume, so no two shares share one.
func snapshotDir(volumePath string) string {
	return path.Clean(volumePath) + ".snapshots"
}

// Linux names of share users and groups carry a prefix, so they never
// collide with the server's own users or the accounts' ones.
const (
	unixUserPrefix  = "racksail-share-"
	unixGroupPrefix = "racksail-group-"
	// sharesGroup owns every share's directory; every share user is a
	// member, Samba acts with it, the NFS clients' anonymous user and the
	// WebDAV server belong to it, so all of them reach every file through
	// the group while nobody else on the server does.
	sharesGroup = "racksail-shares"
	// openGroup is the group new files of an open share belong to
	// (ShareSpec.OpenFiles): users, which has the ID 100 on Debian and on
	// Unraid, whose apps run as its nobody, openUID, in that group.
	openGroup = "users"
	openGID   = 100
	openUID   = 99
)

// unixUser is the Linux user a share user signs in as.
func unixUser(name string) string { return unixUserPrefix + name }

// unixGroup is the Linux group of a share group.
func unixGroup(name string) string { return unixGroupPrefix + name }

// sambaGlobal is what the [global] section says beyond its fixed settings.
type sambaGlobal struct {
	Workgroup    string
	ServerString string
	// Guests is whether any share lets guests in, which maps unknown
	// names to the guest account.
	Guests bool
	// Fruit is whether any share is for Time Machine, which needs the
	// Apple extensions for every connection of a Mac.
	Fruit bool
	// Extra are settings system.samba.global hooks patched in, which
	// replace the fixed ones of the same name.
	Extra map[string]string
}

// sambaShare is one share's section.
type sambaShare struct {
	Name, Comment, Path string
	ReadOnly, Hidden    bool
	Guest               string
	// Read and Write are the Linux users, and groups as @group, that may
	// read or also write.
	Read, Write    []string
	TimeMachine    bool
	TimeMachineMax int64
	Recycle        bool
	// SnapDir holds the share's snapshots, named as shadow_copy2's format
	// reads them; empty without snapshots.
	SnapDir string
	// Open is a share whose files are open to the server's apps.
	Open bool
	// Held is a share of an account the hosting module holds back,
	// suspended or terminated, which nobody reaches until it is let go.
	Held bool
	// Extra are settings system.samba.share hooks patched in.
	Extra map[string]string
}

// sambaConfig is everything smb.conf is rendered from.
type sambaConfig struct {
	Global sambaGlobal
	Shares []sambaShare
}

// sambaLine is one setting of a section.
type sambaLine struct{ key, value string }

// sambaLines are a section's settings in the order they are written.
type sambaLines []sambaLine

func (s sambaLines) get(key string) string {
	for _, l := range s {
		if l.key == key {
			return l.value
		}
	}
	return ""
}

func (s *sambaLines) set(key, value string) {
	for i := range *s {
		if (*s)[i].key == key {
			(*s)[i].value = value
			return
		}
	}
	*s = append(*s, sambaLine{key, value})
}

// patch applies settings hooks patched in: those Racksail writes take
// the new value where they are, and the rest follow in name order, so the
// file changes only when a patch does.
func (s *sambaLines) patch(extra map[string]string) {
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		s.set(k, sambaValue(extra[k]))
	}
}

func (s sambaLines) write(b *bytes.Buffer) {
	for _, l := range s {
		fmt.Fprintf(b, "   %s = %s\n", l.key, l.value)
	}
}

// renderSamba renders smb.conf. Shares come in name order so the file
// changes only when a share does.
func renderSamba(c sambaConfig) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the shares module's settings. Changes made here are replaced.\n\n")
	b.WriteString("[global]\n")
	var g sambaLines
	workgroup := c.Global.Workgroup
	if workgroup == "" {
		workgroup = "WORKGROUP"
	}
	g.set("workgroup", workgroup)
	serverString := c.Global.ServerString
	if serverString == "" {
		serverString = "Racksail"
	}
	g.set("server string", sambaValue(serverString))
	g.set("server role", "standalone server")
	g.set("security", "user")
	g.set("passdb backend", "tdbsam")
	g.set("username map", sambaUserMap)
	g.set("server min protocol", "SMB2_10")
	g.set("smb encrypt", "desired")
	g.set("disable netbios", "yes")
	// The module announces the server through Avahi itself, as the
	// settings say, so Samba never announces it a second time.
	g.set("multicast dns register", "no")
	g.set("smb ports", "445")
	g.set("load printers", "no")
	g.set("printing", "bsd")
	g.set("printcap name", "/dev/null")
	g.set("disable spoolss", "yes")
	g.set("logging", "systemd")
	g.set("log level", "1")
	g.set("unix extensions", "no")
	g.set("wide links", "no")
	g.set("ea support", "yes")
	if c.Global.Guests {
		g.set("map to guest", "Bad User")
		g.set("guest account", "nobody")
	} else {
		g.set("map to guest", "Never")
	}
	if c.Global.Fruit {
		// Macs negotiate the Apple extensions on their first connection, so
		// they are on for every share once one is for Time Machine.
		g.set("vfs objects", "catia fruit streams_xattr")
		g.set("fruit:metadata", "stream")
		// The model Bonjour announces, so Macs draw the server the same
		// before they connect and after.
		g.set("fruit:model", deviceModel)
		g.set("fruit:posix_rename", "yes")
		g.set("fruit:veto_appledouble", "no")
		g.set("fruit:nfs_aces", "no")
		g.set("fruit:wipe_intentionally_left_blank_rfork", "yes")
		g.set("fruit:delete_empty_adfiles", "yes")
	}
	g.patch(c.Global.Extra)
	// The refused sign-ins are logged at whatever level a patch asked for.
	audit := sambaAuthAudit
	if c.Global.Guests {
		audit = sambaGuestAudit
	}
	g.set("log level", g.get("log level")+" "+audit)
	g.write(&b)
	shares := slices.Clone(c.Shares)
	slices.SortFunc(shares, func(a, b sambaShare) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	for _, s := range shares {
		b.WriteString("\n")
		renderSambaShare(&b, c.Global, s)
	}
	return b.Bytes()
}

func renderSambaShare(b *bytes.Buffer, g sambaGlobal, s sambaShare) {
	var l sambaLines
	fmt.Fprintf(b, "[%s]\n", s.Name)
	l.set("path", sambaValue(s.Path))
	if c := sambaValue(s.Comment); c != "" {
		l.set("comment", c)
	}
	l.set("browseable", yesNo(!s.Hidden))
	// A share is writable to everyone it lets in only when guests may
	// write, or when it lets in only those given access and some may
	// write. A share guests may only read lets in every share user too, so
	// it stays read-only to all but the write list, whoever else may write.
	readOnly := s.ReadOnly || s.Guest == GuestRead || s.Guest != GuestWrite && len(s.Write) == 0
	l.set("read only", yesNo(readOnly))
	guests := s.Guest == GuestRead || s.Guest == GuestWrite
	l.set("guest ok", yesNo(guests))
	if !guests {
		users := append(slices.Clone(s.Read), s.Write...)
		slices.Sort(users)
		users = slices.Compact(users)
		if len(users) == 0 {
			// Nobody was given access, so nobody gets in.
			l.set("available", "no")
		} else {
			l.set("valid users", strings.Join(users, " "))
		}
	}
	if s.Held {
		// The account is held back, so nobody gets in, guests included.
		l.set("available", "no")
	}
	if !s.ReadOnly && len(s.Write) > 0 {
		l.set("write list", strings.Join(sorted(s.Write), " "))
	}
	if !readOnly && len(s.Read) > 0 {
		// Those who may only read can't write where the share otherwise
		// lets people.
		l.set("read list", strings.Join(sorted(s.Read), " "))
	}
	// Everything in a share belongs to its group and nobody else, so every
	// share user, guests, NFS clients and the WebDAV server reach the same
	// files through it. An open share's files are for the server's apps
	// too, whichever user they run as.
	group, file, dir := sharesGroup, "0660", "0770"
	if s.Open {
		group, file, dir = openGroup, "0666", "0777"
	}
	l.set("force group", group)
	l.set("create mask", file)
	l.set("force create mode", file)
	l.set("directory mask", dir)
	l.set("force directory mode", dir)
	l.set("inherit acls", "no")
	l.set("hide dot files", "yes")
	var vfs []string
	if g.Fruit {
		vfs = append(vfs, "catia", "fruit", "streams_xattr")
	}
	if s.Recycle {
		vfs = append(vfs, "recycle")
	}
	if s.SnapDir != "" {
		vfs = append(vfs, "shadow_copy2")
	}
	if len(vfs) > 0 {
		l.set("vfs objects", strings.Join(vfs, " "))
	}
	if s.TimeMachine {
		l.set("fruit:time machine", "yes")
		if s.TimeMachineMax > 0 {
			l.set("fruit:time machine max size", sambaSize(s.TimeMachineMax))
		}
	}
	if s.Recycle {
		l.set("recycle:repository", recycleDir+"/%U")
		l.set("recycle:keeptree", "yes")
		l.set("recycle:versions", "yes")
		l.set("recycle:touch", "yes")
		l.set("recycle:touch_mtime", "no")
		l.set("recycle:directory_mode", "0770")
		l.set("recycle:subdir_mode", "0770")
		l.set("recycle:exclude", "*.tmp,*.temp,~$*,*.~*")
		l.set("recycle:exclude_dir", "/tmp,/temp,/cache")
	}
	if s.SnapDir != "" {
		// A Btrfs share's snapshots live beside it rather than inside it,
		// so they never show up in it or count against its quota twice; a
		// ZFS dataset keeps its own in its hidden .zfs directory.
		l.set("shadow:mountpoint", sambaValue(s.Path))
		l.set("shadow:snapdir", sambaValue(s.SnapDir))
		l.set("shadow:format", shadowFormat)
		l.set("shadow:sort", "desc")
		l.set("shadow:localtime", "no")
	}
	l.patch(s.Extra)
	l.write(b)
}

// sambaValue keeps a value on its line: smb.conf has no quoting, so line
// breaks are what would let a value add settings, and a trailing backslash
// would continue the value onto the next setting's line.
func sambaValue(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(strings.TrimSpace(s))
	return strings.TrimSpace(strings.TrimRight(s, "\\"))
}

// sambaSize writes a size the way vfs_fruit reads it.
func sambaSize(n int64) string {
	const (
		kib = 1 << 10
		mib = 1 << 20
		gib = 1 << 30
		tib = 1 << 40
	)
	switch {
	case n%tib == 0:
		return strconv.FormatInt(n/tib, 10) + "T"
	case n%gib == 0:
		return strconv.FormatInt(n/gib, 10) + "G"
	case n%mib == 0:
		return strconv.FormatInt(n/mib, 10) + "M"
	case n%kib == 0:
		return strconv.FormatInt(n/kib, 10) + "K"
	}
	return strconv.FormatInt(n, 10)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return slices.Compact(out)
}

// userMapping maps a name people sign in with to its Linux user.
type userMapping struct{ Unix, Name string }

// renderUserMap renders Samba's username map, which lets share users sign
// in with their own names while Samba acts as their prefixed Linux users.
func renderUserMap(users []userMapping) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the shares module's users. Changes made here are replaced.\n")
	list := slices.Clone(users)
	slices.SortFunc(list, func(a, b userMapping) int { return strings.Compare(a.Name, b.Name) })
	for _, u := range list {
		fmt.Fprintf(&b, "%s = %s\n", u.Unix, u.Name)
	}
	return b.Bytes()
}

// nfsExport is one share's export.
type nfsExport struct {
	// ID is the share's resource ID, which its file system ID comes from,
	// so clients' file handles stay valid across reboots and moves.
	ID       string
	Path     string
	ReadOnly bool
	Clients  []NFSClient
	// Filesystem says the share is a filesystem of its own, as a ZFS
	// dataset is, mounted at Path.
	Filesystem bool
	// Open is a share whose files are open to the server's apps.
	Open bool
}

// nobodyUID is the anonymous user squashed clients act as.
const nobodyUID = 65534

// renderExport renders a share's exports file. Squashed clients act as
// nobody in the shares' group, anonGID, so they reach the share's files
// as the share's other users do; a share without clients exports nothing.
// On an open share they act as they would on an Unraid server, so its apps
// can change what they write.
//
// The shares of a Btrfs or parity pool are directories of one filesystem,
// whose files all belong to that group, so the NFS server checks that
// every file handle a client sends is of a file below the exported share:
// without the check, a client could forge one for another share of the
// pool. A share that is a filesystem of its own needs no such check.
func renderExport(e nfsExport, anonGID int) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the share's settings. Changes made here are replaced.\n")
	anonUID := nobodyUID
	if e.Open {
		anonUID, anonGID = openUID, openGID
	}
	clients := slices.Clone(e.Clients)
	slices.SortFunc(clients, func(a, b NFSClient) int { return strings.Compare(a.Network, b.Network) })
	var parts []string
	for _, c := range clients {
		network, err := parseNetwork(c.Network)
		if err != nil {
			// Validation keeps these out; a bad one is left out rather than
			// breaking the export.
			continue
		}
		opts := []string{"rw"}
		if e.ReadOnly || c.ReadOnly {
			opts[0] = "ro"
		}
		subtree := "subtree_check"
		if e.Filesystem {
			subtree = "no_subtree_check"
		}
		opts = append(opts, "sync", subtree, "sec=sys")
		switch c.squash() {
		case SquashRoot:
			opts = append(opts, "root_squash")
		case SquashNone:
			opts = append(opts, "no_root_squash")
		default:
			opts = append(opts, "all_squash")
		}
		opts = append(opts, "anonuid="+strconv.Itoa(anonUID), "anongid="+strconv.Itoa(anonGID), "fsid="+exportFSID(e.ID))
		parts = append(parts, network+"("+strings.Join(opts, ",")+")")
	}
	if len(parts) > 0 {
		fmt.Fprintf(&b, "%s %s\n", exportPath(e.Path), strings.Join(parts, " "))
	}
	return b.Bytes()
}

// exportPath escapes what /etc/exports reads as separators.
func exportPath(p string) string {
	var b strings.Builder
	for _, r := range path.Clean(p) {
		if r == ' ' || r == '\t' || r == '\\' || r == '#' || r == '"' {
			fmt.Fprintf(&b, "\\%03o", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// exportFSID is a share's NFS file system ID: a UUID from its resource ID,
// since Btrfs subvolumes share their file system's.
func exportFSID(id string) string {
	sum := sha256.Sum256([]byte("racksail-share:" + id))
	h := sum[:16]
	h[6] = h[6]&0x0f | 0x50
	h[8] = h[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

// nfsServerConf keeps the NFS server to version 4, which needs port 2049
// alone: version 3 would also need rpcbind and mountd's ports, which the
// firewall never opens.
const nfsServerConf = `# Written by Racksail. The shares module serves NFS version 4 only.
[nfsd]
vers3=n
vers4=y
vers4.0=y
vers4.1=y
vers4.2=y
`
