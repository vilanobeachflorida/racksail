package shares

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// smbd runs as root, so the agent takes only the smb.conf renderSamba
// writes: its sections, its directives, and values that can't name a
// program, a path outside the data disks, or root. Directives such as
// root preexec, add user script or force user never pass.

type sambaRule func(value string) bool

func fixed(want string) sambaRule { return func(v string) bool { return v == want } }

func oneOf(values ...string) sambaRule {
	return func(v string) bool {
		for _, w := range values {
			if v == w {
				return true
			}
		}
		return false
	}
}

// freeText is a description: smb.conf runs nothing from these.
func freeText(v string) bool {
	return !strings.HasSuffix(v, `\`) && !strings.ContainsAny(v, "\r\n\x00")
}

func dataPath(v string) bool {
	return path.Clean(v) == v && strings.HasPrefix(v, system.DataDisksDir+"/") && !strings.Contains(v, "%")
}

var sambaPrincipal = regexp.MustCompile(`^[@+&]{0,2}[a-z][a-z0-9._-]{0,40}$`)

func principals(v string) bool {
	if v == "" {
		return false
	}
	for _, p := range strings.Fields(v) {
		if !sambaPrincipal.MatchString(p) || strings.TrimLeft(p, "@+&") == "root" {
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

var sambaSizePattern = regexp.MustCompile(`^[0-9]{1,15}[KMGT]?$`)

var sambaWorkgroup = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)

var sambaGlobalRules = map[string]sambaRule{
	"workgroup":     sambaWorkgroup.MatchString,
	"server string": freeText,
	"server role":   fixed("standalone server"), "security": fixed("user"), "passdb backend": fixed("tdbsam"),
	"username map": fixed(sambaUserMap), "server min protocol": fixed("SMB2_10"), "smb encrypt": fixed("desired"),
	"disable netbios": fixed("yes"), "smb ports": fixed("445"), "load printers": fixed("no"),
	"printing": fixed("bsd"), "printcap name": fixed("/dev/null"), "disable spoolss": fixed("yes"),
	"logging": fixed("systemd"), "log level": fixed("1"), "unix extensions": fixed("no"), "ea support": fixed("yes"),
	"map to guest": oneOf("Bad User", "Never"), "guest account": fixed("nobody"), "vfs objects": vfsObjects,
	"fruit:metadata": fixed("stream"), "fruit:model": fixed("MacSamba"), "fruit:posix_rename": fixed("yes"),
	"fruit:veto_appledouble": fixed("no"), "fruit:nfs_aces": fixed("no"),
	"fruit:wipe_intentionally_left_blank_rfork": fixed("yes"), "fruit:delete_empty_adfiles": fixed("yes"),
}

var sambaShareRules = map[string]sambaRule{
	"path": dataPath, "comment": freeText,
	"browseable": oneOf("yes", "no"), "read only": oneOf("yes", "no"), "guest ok": oneOf("yes", "no"),
	"available": fixed("no"), "valid users": principals, "write list": principals, "read list": principals,
	"force group": fixed(sharesGroup), "create mask": fixed("0664"), "force create mode": fixed("0660"),
	"directory mask": fixed("2775"), "force directory mode": fixed("2770"), "inherit acls": fixed("no"),
	"hide dot files": fixed("yes"), "vfs objects": vfsObjects,
	"fruit:time machine": fixed("yes"), "fruit:time machine max size": sambaSizePattern.MatchString,
	"recycle:repository": fixed(recycleDir + "/%U"), "recycle:keeptree": fixed("yes"), "recycle:versions": fixed("yes"),
	"recycle:touch": fixed("yes"), "recycle:touch_mtime": fixed("no"), "recycle:directory_mode": fixed("0770"),
	"recycle:subdir_mode": fixed("0770"), "recycle:exclude": fixed("*.tmp,*.temp,~$*,*.~*"),
	"recycle:exclude_dir": fixed("/tmp,/temp,/cache"),
	"shadow:mountpoint":   dataPath, "shadow:snapdir": dataPath, "shadow:format": fixed("@GMT-%Y.%m.%d-%H.%M.%S"),
	"shadow:sort": fixed("desc"), "shadow:localtime": fixed("no"),
}

var sambaSection = regexp.MustCompile(`^\[([^\]]*)\]$`)

// checkSambaConfig reports the first thing in an smb.conf that renderSamba
// wouldn't have written.
func checkSambaConfig(conf []byte) error {
	section := ""
	seen := map[string]bool{}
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
			case section != "" && (!shareNamePattern.MatchString(m[1]) || name == "global" || name == "homes" || name == "printers"):
				return fmt.Errorf("line %d: %q isn't a share name", n+1, m[1])
			case seen[name]:
				return fmt.Errorf("line %d: [%s] appears twice", n+1, m[1])
			}
			seen[name] = true
			section = name
			continue
		}
		key, value, ok := strings.Cut(trimmed, " = ")
		if !ok || section == "" {
			return fmt.Errorf("line %d isn't a setting Racksail writes", n+1)
		}
		rules := sambaShareRules
		if section == "global" {
			rules = sambaGlobalRules
		}
		rule, ok := rules[strings.TrimSpace(key)]
		if !ok {
			return fmt.Errorf("line %d: %q isn't a setting Racksail writes there", n+1, strings.TrimSpace(key))
		}
		if !rule(strings.TrimSpace(value)) {
			return fmt.Errorf("line %d: %s can't be %q", n+1, strings.TrimSpace(key), strings.TrimSpace(value))
		}
	}
	if !seen["global"] {
		return fmt.Errorf("the configuration has no [global] section")
	}
	return nil
}

var sambaMapLine = regexp.MustCompile(`^(\S+) = ([a-z][a-z0-9._-]{0,16})$`)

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
