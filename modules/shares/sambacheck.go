package shares

import (
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// smbd runs as root, so the agent takes only the smb.conf renderSamba
// writes: its sections, its directives, the settings hooks may patch in,
// and values that can't name a program, a path outside the data disks, or
// root. Directives such as root preexec, add user script or force user
// never pass.

type sambaRule func(value string) bool

func fixed(want string) sambaRule { return func(v string) bool { return v == want } }

func oneOf(values ...string) sambaRule {
	return func(v string) bool { return slices.Contains(values, v) }
}

func intRange(lo, hi int) sambaRule {
	return func(v string) bool {
		n, err := strconv.Atoi(v)
		return err == nil && n >= lo && n <= hi && strconv.Itoa(n) == v
	}
}

// either takes what any of the rules takes.
func either(rules ...sambaRule) sambaRule {
	return func(v string) bool {
		return slices.ContainsFunc(rules, func(r sambaRule) bool { return r(v) })
	}
}

var yesOrNo = oneOf("yes", "no")

// freeText is a description: smb.conf runs nothing from these.
func freeText(v string) bool {
	return !strings.HasSuffix(v, `\`) && !strings.ContainsAny(v, "\r\n\x00")
}

func dataPath(v string) bool {
	return path.Clean(v) == v && strings.HasPrefix(v, system.DataDisksDir+"/") && !strings.ContainsAny(v, "%\\\x00")
}

// sharePath is a share's directory as checkSharePath takes it: two levels
// into a pool at least, so no section shares a whole pool.
func sharePath(v string) bool { return checkSharePath(v) == nil }

var sambaPrincipal = lazyregexp.New(`^[@+&]{0,2}[a-z][a-z0-9._-]{0,40}$`)

// principals are the users and groups a share lets in: share users' and
// share groups' Linux names alone, never root or anyone else the server
// has, who have no Samba account anyway.
func principals(v string) bool {
	if v == "" {
		return false
	}
	for _, p := range strings.Fields(v) {
		if !sambaPrincipal.MatchString(p) {
			return false
		}
		name := strings.TrimLeft(p, "@+&")
		if !strings.HasPrefix(name, unixUserPrefix) && !strings.HasPrefix(name, unixGroupPrefix) {
			return false
		}
	}
	return true
}

func vfsObjects(v string) bool {
	for _, o := range strings.Fields(v) {
		if !oneOf("catia", "fruit", "streams_xattr", "recycle", "shadow_copy2")(o) {
			return false
		}
	}
	return v != ""
}

// networks are addresses and networks, as hosts allow and hosts deny take
// them.
func networks(v string) bool {
	if v == "" {
		return false
	}
	for _, n := range strings.Fields(strings.ReplaceAll(v, ",", " ")) {
		if _, err := netip.ParsePrefix(n); err == nil {
			continue
		}
		if _, err := netip.ParseAddr(n); err != nil {
			return false
		}
	}
	return true
}

var vetoPattern = lazyregexp.New(`^(/[A-Za-z0-9 ._*?~$#-]+)+/$`)

// vetoList is a list of names as veto files and hide files take them,
// such as /.DS_Store/Thumbs.db/: plain names and wildcards, never a %
// that Samba would expand.
func vetoList(v string) bool { return vetoPattern.MatchString(v) && len(v) <= 1024 }

var sambaSizePattern = lazyregexp.New(`^[0-9]{1,15}[KMGT]?$`)

var sambaWorkgroup = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)

// sambaGlobalPatches are what system.samba.global hooks may set, and to
// what: only ever as strict as Racksail's own settings or stricter.
var sambaGlobalPatches = map[string]sambaRule{
	"server min protocol":          oneOf("SMB2_10", "SMB3", "SMB3_00", "SMB3_02", "SMB3_11"),
	"smb encrypt":                  oneOf("desired", "required"),
	"server signing":               oneOf("default", "desired", "mandatory"),
	"log level":                    intRange(0, 3),
	"deadtime":                     intRange(0, 1440),
	"hosts allow":                  networks,
	"hosts deny":                   networks,
	"server multi channel support": yesOrNo,
	"strict sync":                  yesOrNo,
	"aio read size":                intRange(0, 1<<20),
	"aio write size":               intRange(0, 1<<20),
}

// sambaSharePatches are what system.samba.share hooks may set on a share.
var sambaSharePatches = map[string]sambaRule{
	"hosts allow":             networks,
	"hosts deny":              networks,
	"max connections":         intRange(0, 100000),
	"veto files":              vetoList,
	"hide files":              vetoList,
	"case sensitive":          oneOf("auto", "yes", "no"),
	"strict sync":             yesOrNo,
	"oplocks":                 yesOrNo,
	"level2 oplocks":          yesOrNo,
	"smb encrypt":             oneOf("desired", "required"),
	"access based share enum": yesOrNo,
	"hide unreadable":         yesOrNo,
	"store dos attributes":    yesOrNo,
}

var sambaGlobalRules = audited(withPatches(map[string]sambaRule{
	"workgroup":     sambaWorkgroup.MatchString,
	"server string": freeText,
	"server role":   fixed("standalone server"), "security": fixed("user"), "passdb backend": fixed("tdbsam"),
	"username map": fixed(sambaUserMap), "server min protocol": fixed("SMB2_10"), "smb encrypt": fixed("desired"),
	"disable netbios": fixed("yes"), "multicast dns register": fixed("no"), "smb ports": fixed("445"), "load printers": fixed("no"),
	"printing": fixed("bsd"), "printcap name": fixed("/dev/null"), "disable spoolss": fixed("yes"),
	"logging": fixed("systemd"), "log level": auditedLogLevel, "unix extensions": fixed("no"), "wide links": fixed("no"),
	"ea support": fixed("yes"), "map to guest": oneOf("Bad User", "Never"), "guest account": fixed("nobody"),
	"vfs objects": vfsObjects, "fruit:metadata": fixed("stream"), "fruit:model": fixed(deviceModel),
	"fruit:posix_rename": fixed("yes"), "fruit:veto_appledouble": fixed("no"), "fruit:nfs_aces": fixed("no"),
	"fruit:wipe_intentionally_left_blank_rfork": fixed("yes"), "fruit:delete_empty_adfiles": fixed("yes"),
}, sambaGlobalPatches))

// audited holds the log level to the ones renderSamba writes: it adds the
// audit of refused sign-ins to whatever level a patch asked for, so a level
// without it, which a patch's rule alone would take, never passes.
func audited(rules map[string]sambaRule) map[string]sambaRule {
	rules["log level"] = auditedLogLevel
	return rules
}

var sambaShareRules = withPatches(map[string]sambaRule{
	"path": sharePath, "comment": freeText,
	"browseable": yesOrNo, "read only": yesOrNo, "guest ok": yesOrNo,
	"available": fixed("no"), "valid users": principals, "write list": principals, "read list": principals,
	"force group": oneOf(sharesGroup, openGroup), "create mask": oneOf("0660", "0666"), "force create mode": oneOf("0660", "0666"),
	"directory mask": oneOf("0770", "0777"), "force directory mode": oneOf("0770", "0777"), "inherit acls": fixed("no"),
	"hide dot files": fixed("yes"), "vfs objects": vfsObjects,
	"fruit:time machine": fixed("yes"), "fruit:time machine max size": sambaSizePattern.MatchString,
	"recycle:repository": fixed(recycleDir + "/%U"), "recycle:keeptree": fixed("yes"), "recycle:versions": fixed("yes"),
	"recycle:touch": fixed("yes"), "recycle:touch_mtime": fixed("no"), "recycle:directory_mode": fixed("0770"),
	"recycle:subdir_mode": fixed("0770"), "recycle:exclude": fixed("*.tmp,*.temp,~$*,*.~*"),
	"recycle:exclude_dir": fixed("/tmp,/temp,/cache"),
	"shadow:mountpoint":   sharePath, "shadow:snapdir": sharePath, "shadow:format": fixed(shadowFormat),
	"shadow:sort": fixed("desc"), "shadow:localtime": fixed("no"),
}, sambaSharePatches)

// withPatches adds what hooks may patch in to the rules of what Racksail
// writes itself: a setting both have takes either's values.
func withPatches(own, patches map[string]sambaRule) map[string]sambaRule {
	out := map[string]sambaRule{}
	for k, r := range own {
		out[k] = r
	}
	for k, r := range patches {
		if have, ok := out[k]; ok {
			out[k] = either(have, r)
			continue
		}
		out[k] = r
	}
	return out
}

// auditedLogLevel is the log level renderSamba writes: Racksail's own or
// one a patch asked for, with the sign-ins Samba refuses logged, and the
// sessions it sets up too where guests are let in.
func auditedLogLevel(v string) bool {
	level, audit, ok := strings.Cut(v, " ")
	return ok && (audit == sambaAuthAudit || audit == sambaGuestAudit) && intRange(0, 3)(level)
}

var sambaSection = lazyregexp.New(`^\[([^\]]*)\]$`)

// sambaPaths returns the paths smb.conf names, for the agent to check
// against links.
func sambaPaths(conf []byte) []string {
	var out []string
	for _, line := range strings.Split(string(conf), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "path", "shadow:mountpoint", "shadow:snapdir":
			out = append(out, strings.TrimSpace(value))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// checkShadow holds a share's snapshot settings to its own: shadow_copy2
// shows what is in the snapshot directory as earlier versions of the
// share's files, so it may only name the share's own snapshots, beside a
// Btrfs share or in a ZFS dataset's hidden directory.
func checkShadow(section string, values map[string]string) error {
	mount, snapdir := values["shadow:mountpoint"], values["shadow:snapdir"]
	if mount == "" && snapdir == "" {
		return nil
	}
	share := values["path"]
	switch {
	case share == "" || mount != share:
		return fmt.Errorf("[%s] takes its snapshots of somewhere other than its own path", section)
	case snapdir != snapshotDir(share) && snapdir != path.Join(share, ".zfs", "snapshot"):
		return fmt.Errorf("[%s] shows snapshots other than its own", section)
	}
	return nil
}

// checkSection checks what a section says as a whole once it ends: a
// share's section names the directory it shares, as every one Racksail
// writes does, and its snapshots are its own; [global] logs the sessions
// Samba sets up only where guests are let in.
func checkSection(section string, values map[string]string) error {
	if section == "global" {
		switch _, audit, _ := strings.Cut(values["log level"], " "); {
		case audit == sambaGuestAudit && values["map to guest"] != "Bad User":
			return fmt.Errorf("[global] logs the sessions Samba sets up without letting guests in")
		case audit != sambaAuthAudit && audit != sambaGuestAudit:
			return fmt.Errorf("[global] doesn't log the sign-ins Samba refuses")
		}
	}
	if section != "" && section != "global" && values["path"] == "" {
		return fmt.Errorf("[%s] shares no path", section)
	}
	return checkShadow(section, values)
}

// checkSambaConfig reports the first thing in an smb.conf that renderSamba
// wouldn't have written.
func checkSambaConfig(conf []byte) error {
	section := ""
	seen := map[string]bool{}
	keys := map[string]bool{}
	values := map[string]string{}
	for n, line := range strings.Split(string(conf), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasSuffix(trimmed, `\`) {
			return fmt.Errorf("line %d continues onto the next one", n+1)
		}
		if m := sambaSection.FindStringSubmatch(trimmed); m != nil {
			name := strings.ToLower(m[1])
			switch {
			case section == "" && name != "global":
				return fmt.Errorf("line %d: the configuration starts with [global]", n+1)
			case section != "" && (!shareNamePattern.MatchString(m[1]) || slices.Contains(reservedShareNames, name)):
				return fmt.Errorf("line %d: %q isn't a share name", n+1, m[1])
			case seen[name]:
				return fmt.Errorf("line %d: [%s] appears twice", n+1, m[1])
			}
			if err := checkSection(section, values); err != nil {
				return err
			}
			seen[name] = true
			section = name
			keys = map[string]bool{}
			values = map[string]string{}
			continue
		}
		key, value, ok := strings.Cut(trimmed, " = ")
		if !ok || section == "" {
			return fmt.Errorf("line %d isn't a setting Racksail writes", n+1)
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		rules := sambaShareRules
		if section == "global" {
			rules = sambaGlobalRules
		}
		rule, ok := rules[key]
		if !ok {
			return fmt.Errorf("line %d: %q isn't a setting Racksail writes there", n+1, key)
		}
		if keys[key] {
			return fmt.Errorf("line %d: %s is set twice in [%s]", n+1, key, section)
		}
		keys[key] = true
		if !rule(value) {
			return fmt.Errorf("line %d: %s can't be %q", n+1, key, value)
		}
		values[key] = value
	}
	if !seen["global"] {
		return fmt.Errorf("the configuration has no [global] section")
	}
	return checkSection(section, values)
}

var sambaMapLine = lazyregexp.New(`^(\S+) = ([a-z][a-z0-9._-]{0,16})$`)

// checkUserMap takes only lines that map a share user's name to its own
// Linux user, so no name can be mapped onto root or a system account.
func checkUserMap(m []byte) error {
	for n, line := range strings.Split(string(m), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := sambaMapLine.FindStringSubmatch(line)
		if parts == nil || !linuxUserPattern.MatchString(parts[1]) || parts[1] != unixUser(parts[2]) {
			return fmt.Errorf("line %d of the username map isn't one Racksail writes", n+1)
		}
	}
	return nil
}

// checkSambaPatch checks the settings a hook patched into a section's
// document against what hooks may set there.
func checkSambaPatch(rules map[string]sambaRule, doc map[string]any) (map[string]string, error) {
	raw, ok := doc["settings"].(map[string]any)
	if !ok {
		if doc["settings"] != nil {
			return nil, fmt.Errorf("the settings aren't a map of names to values")
		}
		return nil, nil
	}
	out := map[string]string{}
	for k, v := range raw {
		rule, ok := rules[k]
		if !ok {
			return nil, fmt.Errorf("%s isn't a setting hooks may patch", k)
		}
		var value string
		switch x := v.(type) {
		case string:
			value = x
		case bool:
			value = yesNo(x)
		case float64:
			value = strconv.FormatFloat(x, 'f', -1, 64)
		case int:
			value = strconv.Itoa(x)
		default:
			return nil, fmt.Errorf("%s needs a value of one line", k)
		}
		if !rule(value) {
			return nil, fmt.Errorf("%s can't be %q", k, value)
		}
		out[k] = value
	}
	return out, nil
}
