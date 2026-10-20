package shares

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Where the module's files go on the server.
const (
	sambaUserMap    = "/etc/samba/racksail-users.map"
	recycleDir      = ".recycle"
	snapshotDirName = "snapshots"
)

// snapshotDir is where a share's snapshots go: beside its volume's
// directory, in the directory the storage module made for the share.
func snapshotDir(volumePath string) string {
	return path.Join(path.Dir(path.Clean(volumePath)), snapshotDirName)
}

// Linux names of share users and groups carry a prefix, so they never
// collide with the server's own users or the accounts' ones.
const (
	unixUserPrefix  = "racksail-share-"
	unixGroupPrefix = "racksail-group-"
	// sharesGroup owns every share's directory; every share user is a
	// member, and Samba acts with it, so guests write where shares let
	// them.
	sharesGroup = "racksail-shares"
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
	// SnapDir holds the share's snapshots, named as Windows' previous
	// versions want them; empty without snapshots.
	SnapDir string
}

// sambaConfig is everything smb.conf is rendered from.
type sambaConfig struct {
	Global sambaGlobal
	Shares []sambaShare
}

// renderSamba renders smb.conf. Shares come in name order so the file
// changes only when a share does.
func renderSamba(c sambaConfig) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the shares module's settings. Changes made here are replaced.\n\n")
	b.WriteString("[global]\n")
	set := func(key, value string) { fmt.Fprintf(&b, "   %s = %s\n", key, value) }
	workgroup := c.Global.Workgroup
	if workgroup == "" {
		workgroup = "WORKGROUP"
	}
	set("workgroup", workgroup)
	serverString := c.Global.ServerString
	if serverString == "" {
		serverString = "Racksail"
	}
	set("server string", sambaValue(serverString))
	set("server role", "standalone server")
	set("security", "user")
	set("passdb backend", "tdbsam")
	set("username map", sambaUserMap)
	set("server min protocol", "SMB2_10")
	set("smb encrypt", "desired")
	set("disable netbios", "yes")
	set("smb ports", "445")
	set("load printers", "no")
	set("printing", "bsd")
	set("printcap name", "/dev/null")
	set("disable spoolss", "yes")
	set("logging", "systemd")
	set("log level", "1")
	set("unix extensions", "no")
	set("ea support", "yes")
	if c.Global.Guests {
		set("map to guest", "Bad User")
		set("guest account", "nobody")
	} else {
		set("map to guest", "Never")
	}
	if c.Global.Fruit {
		// Macs negotiate the Apple extensions on their first connection, so
		// they are on for every share once one is for Time Machine.
		set("vfs objects", "catia fruit streams_xattr")
		set("fruit:metadata", "stream")
		set("fruit:model", "MacSamba")
		set("fruit:posix_rename", "yes")
		set("fruit:veto_appledouble", "no")
		set("fruit:nfs_aces", "no")
		set("fruit:wipe_intentionally_left_blank_rfork", "yes")
		set("fruit:delete_empty_adfiles", "yes")
	}
	shares := slices.Clone(c.Shares)
	slices.SortFunc(shares, func(a, b sambaShare) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	for _, s := range shares {
		b.WriteString("\n")
		renderSambaShare(&b, c.Global, s)
	}
	return b.Bytes()
}

func renderSambaShare(b *bytes.Buffer, g sambaGlobal, s sambaShare) {
	set := func(key, value string) { fmt.Fprintf(b, "   %s = %s\n", key, value) }
	fmt.Fprintf(b, "[%s]\n", s.Name)
	set("path", sambaValue(s.Path))
	if s.Comment != "" {
		set("comment", sambaValue(s.Comment))
	}
	set("browseable", yesNo(!s.Hidden))
	set("read only", yesNo(s.ReadOnly || len(s.Write) == 0 && s.Guest != GuestWrite))
	guests := s.Guest == GuestRead || s.Guest == GuestWrite
	set("guest ok", yesNo(guests))
	if !guests {
		users := append(slices.Clone(s.Read), s.Write...)
		slices.Sort(users)
		users = slices.Compact(users)
		if len(users) == 0 {
			// Nobody was given access, so nobody gets in.
			set("available", "no")
		} else {
			set("valid users", strings.Join(users, " "))
		}
	}
	if !s.ReadOnly && len(s.Write) > 0 {
		set("write list", strings.Join(sorted(s.Write), " "))
	}
	if len(s.Read) > 0 && (!s.ReadOnly && (len(s.Write) > 0 || s.Guest == GuestWrite)) {
		// Those who may only read can't write where the share otherwise
		// lets people.
		set("read list", strings.Join(sorted(s.Read), " "))
	}
	set("force group", sharesGroup)
	set("create mask", "0664")
	set("force create mode", "0660")
	set("directory mask", "2775")
	set("force directory mode", "2770")
	set("inherit acls", "no")
	set("hide dot files", "yes")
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
		set("vfs objects", strings.Join(vfs, " "))
	}
	if s.TimeMachine {
		set("fruit:time machine", "yes")
		if s.TimeMachineMax > 0 {
			set("fruit:time machine max size", sambaSize(s.TimeMachineMax))
		}
	}
	if s.Recycle {
		set("recycle:repository", recycleDir+"/%U")
		set("recycle:keeptree", "yes")
		set("recycle:versions", "yes")
		set("recycle:touch", "yes")
		set("recycle:touch_mtime", "no")
		set("recycle:directory_mode", "0770")
		set("recycle:subdir_mode", "0770")
		set("recycle:exclude", "*.tmp,*.temp,~$*,*.~*")
		set("recycle:exclude_dir", "/tmp,/temp,/cache")
	}
	if s.SnapDir != "" {
		// Snapshots live beside the share rather than inside it, so they
		// never show up in it or count against its quota twice.
		set("shadow:mountpoint", sambaValue(s.Path))
		set("shadow:snapdir", sambaValue(s.SnapDir))
		set("shadow:format", "@GMT-%Y.%m.%d-%H.%M.%S")
		set("shadow:sort", "desc")
		set("shadow:localtime", "no")
	}
}

// sambaValue keeps a value on its line: smb.conf has no quoting, so line
// breaks are what would let a value add settings, and a trailing backslash
// would continue the value onto the next setting's line.
func sambaValue(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(s))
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

// nfsExport is one share's line in the exports file.
type nfsExport struct {
	// ID is the share's resource ID, which its file system ID comes from,
	// so clients' file handles stay valid across reboots and moves.
	ID       string
	Path     string
	ReadOnly bool
	Clients  []NFSClient
}

// renderExports renders the module's exports file.
func renderExports(exports []nfsExport) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by Racksail from the shares module's settings. Changes made here are replaced.\n")
	list := slices.Clone(exports)
	slices.SortFunc(list, func(a, b nfsExport) int { return strings.Compare(a.Path, b.Path) })
	for _, e := range list {
		clients := slices.Clone(e.Clients)
		slices.SortFunc(clients, func(a, b NFSClient) int { return strings.Compare(a.Network, b.Network) })
		var parts []string
		for _, c := range clients {
			network, err := parseNetwork(c.Network)
			if err != nil {
				// Validation keeps these out; a bad one is left out rather
				// than breaking every export.
				continue
			}
			opts := []string{"rw"}
			if e.ReadOnly || c.ReadOnly {
				opts[0] = "ro"
			}
			opts = append(opts, "sync", "no_subtree_check", "sec=sys")
			switch c.squash() {
			case SquashAll:
				opts = append(opts, "all_squash")
			case SquashNone:
				opts = append(opts, "no_root_squash")
			default:
				opts = append(opts, "root_squash")
			}
			opts = append(opts, "fsid="+exportFSID(e.ID))
			parts = append(parts, network+"("+strings.Join(opts, ",")+")")
		}
		if len(parts) == 0 {
			continue
		}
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
