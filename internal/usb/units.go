package usb

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The units only a server that runs from a stick has. They come with the
// image, so no installed server ever sees them.
const (
	StartUnit     = "racksail-usb-start.service"
	KeepUnit      = "racksail-usb-keep.service"
	keepPath      = "racksail-usb-keep.path"
	keepTimer     = "racksail-usb-keep.timer"
	guardUnit     = "racksail-usb-guard.service"
	guardTimer    = "racksail-usb-guard.timer"
	localeUnit    = "racksail-usb-locale.service"
	sshDropIn     = system.UnitDir + "/ssh.service.d/racksail-usb.conf"
	journalDropIn = system.UnitDir + "/systemd-journal-flush.service.d/racksail-usb.conf"
	udevRule      = system.UdevRulesDir + "/90-racksail-usb.rules"
	docs          = "https://vilanobeachflorida.github.io/racksail/install/usb-stick/"
	fromStick     = "boot=racksail"
	startBudget   = "20min"
)

//go:embed grub.cfg
var grubConfig []byte

// TrialTime is how long what a server tries has to prove itself.
const TrialTime = 15 * time.Minute

// watched are the files and folders whose changes are kept. The others of
// keptFiles are looked at every hour.
var watched = []string{
	RecordFile,
	"/etc/passwd", "/etc/shadow", "/etc/group", "/etc/gshadow", "/etc/subuid", "/etc/subgid",
	"/etc/hostname", "/etc/hosts", "/etc/machine-id", "/etc/localtime", "/etc/default/keyboard", "/etc/default/locale", "/etc/locale.gen",
	"/etc/ssh", system.SSHConfigDir, system.NetworkdDir, ConfigFile, system.ConfigFile, panelCert, system.FirewallBootFile,
}

// Units renders the units, which run the racksail at binary.
func Units(binary string) (map[string][]byte, error) {
	files := map[string]system.UnitFile{}

	// The data has to be in its place before anything uses the folders it
	// is in: the journal, what makes users and temporary folders, and
	// every service.
	var start system.UnitFile
	start.Section("Unit").Add("Description", "Racksail's data on its pool").Add("Documentation", docs).
		Add("DefaultDependencies", "no").Add("ConditionKernelCommandLine", fromStick).
		Add("Wants", "systemd-udevd.service systemd-udev-trigger.service").
		Add("After", "systemd-remount-fs.service systemd-udevd.service systemd-udev-trigger.service systemd-modules-load.service").
		Add("Before", "local-fs.target systemd-journal-flush.service systemd-tmpfiles-setup.service systemd-sysctl.service systemd-random-seed.service "+
			"systemd-timesyncd.service systemd-tpm2-setup.service apparmor.service "+system.FirewallBootUnitName+" shutdown.target").
		Add("Conflicts", "shutdown.target")
	start.Section("Service").Add("Type", "oneshot").Add("RemainAfterExit", "yes").
		Add("Environment", "HOME=/root").Add("ExecStart", binary+" usb start").Add("TimeoutStartSec", startBudget)
	start.Section("Install").Add("WantedBy", "local-fs.target")
	files[StartUnit] = start

	var keep system.UnitFile
	keep.Section("Unit").Add("Description", "Keep this server's settings on its USB stick").Add("Documentation", docs).
		Add("ConditionKernelCommandLine", fromStick).Add("After", StartUnit).
		// It runs as often as files change, which is in bursts.
		Add("StartLimitIntervalSec", "0")
	keep.Section("Service").Add("Type", "oneshot").Add("Environment", "HOME=/root").Add("ExecStart", binary+" usb keep").Add("Nice", "10")
	files[KeepUnit] = keep

	var watch system.UnitFile
	watch.Section("Unit").Add("Description", "Watch the settings the USB stick keeps").Add("Documentation", docs).
		Add("ConditionKernelCommandLine", fromStick).Add("After", StartUnit)
	watch.Section("Path").Add("PathChanged", watched...).Add("Unit", KeepUnit)
	watch.Section("Install").Add("WantedBy", "multi-user.target")
	files[keepPath] = watch

	var timer system.UnitFile
	timer.Section("Unit").Add("Description", "Look for settings the USB stick lacks").Add("Documentation", docs).
		Add("ConditionKernelCommandLine", fromStick)
	timer.Section("Timer").Add("OnBootSec", "1min").Add("OnUnitActiveSec", "1h").Add("Unit", KeepUnit)
	timer.Section("Install").Add("WantedBy", "timers.target")
	files[keepTimer] = timer

	// An image that doesn't prove itself leaves by the server starting
	// again, into the one before. That also goes for one whose Racksail
	// can't run at all, so a guard that fails restarts the server, and
	// neither it nor its timer waits for anything else to start. It is the
	// image's own Racksail that goes back from one updated since.
	var guard system.UnitFile
	guard.Section("Unit").Add("Description", "Go back from an image or a Racksail that doesn't work").Add("Documentation", docs).
		Add("DefaultDependencies", "no").Add("ConditionKernelCommandLine", fromStick).Add("ConditionPathExists", ProvingFile).
		Add("Conflicts", "shutdown.target").Add("Before", "shutdown.target").Add("FailureAction", "reboot")
	guard.Section("Service").Add("Type", "oneshot").Add("Environment", "HOME=/root").Add("ExecStart", rootDir+binary+" usb guard")
	files[guardUnit] = guard

	var trial system.UnitFile
	trial.Section("Unit").Add("Description", "Give what the server tries time to prove itself").Add("Documentation", docs).
		Add("DefaultDependencies", "no").Add("ConditionKernelCommandLine", fromStick).
		Add("Conflicts", "shutdown.target").Add("Before", "shutdown.target")
	trial.Section("Timer").Add("OnActiveSec", strconv.Itoa(int(TrialTime.Minutes()))+"min").Add("Unit", guardUnit)
	trial.Section("Install").Add("WantedBy", "timers.target")
	files[guardTimer] = trial

	// The image has one language, and programs go by others only once they
	// were made. What was is in memory.
	var locale system.UnitFile
	locale.Section("Unit").Add("Description", "Make the server's languages").Add("Documentation", docs).
		Add("ConditionKernelCommandLine", fromStick).Add("After", StartUnit)
	locale.Section("Service").Add("Type", "oneshot").Add("ExecStart", "/usr/sbin/locale-gen --keep-existing").Add("Nice", "10")
	locale.Section("Install").Add("WantedBy", "multi-user.target")
	files[localeUnit] = locale

	// The data moves with nothing running that could change it meanwhile:
	// the server changes to a target that has only this service, and back to
	// the usual one when that fails. When it works, the server starts again.
	var target system.UnitFile
	target.Section("Unit").Add("Description", "Racksail's data on its way to a pool").Add("Documentation", docs).
		Add("ConditionKernelCommandLine", fromStick).Add("AllowIsolate", "yes").
		Add("Requires", "sysinit.target "+moveUnit).Add("After", "sysinit.target")
	files[MoveTarget] = target

	var move system.UnitFile
	move.Section("Unit").Add("Description", "Move Racksail's data to its pool").Add("Documentation", docs).
		Add("DefaultDependencies", "no").Add("ConditionKernelCommandLine", fromStick).
		Add("Requires", "sysinit.target").Add("After", "sysinit.target").
		Add("Conflicts", "shutdown.target").Add("Before", "shutdown.target").
		Add("SuccessAction", "reboot").Add("OnFailure", "default.target").Add("OnFailureJobMode", "isolate")
	// The journal closes its files on disk first, so that whole ones are
	// copied.
	move.Section("Service").Add("Type", "oneshot").Add("Environment", "HOME=/root").
		Add("ExecStartPre", "-"+progJournalctl+" --relinquish-var").Add("ExecStart", binary+" usb move").
		Add("ExecStopPost", "-"+progJournalctl+" --flush").
		Add("StandardOutput", "journal+console").Add("TimeoutStartSec", "infinity")
	files[moveUnit] = move

	out := make(map[string][]byte, len(files))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		u := files[name]
		raw, err := u.Render()
		if err != nil {
			return nil, fmt.Errorf("rendering %s: %w", name, err)
		}
		out[name] = raw
	}
	return out, nil
}

// EnabledUnits are the units of Units that start with the server.
func EnabledUnits() []string {
	return []string{StartUnit, keepPath, keepTimer, guardTimer, localeUnit}
}

// OtherFiles are the rest of what only a server that runs from a stick has,
// by path: the udev rule that writes what the stick missed as soon as it is
// plugged in again, the network configuration of a server that has none of
// its own yet, what makes a new server's SSH keys, since the image can't
// have any, and what has the journal let go of the data pool in time when
// the server stops, which systemd sees to itself only for mounts it makes.
func OtherFiles() map[string][]byte {
	return map[string][]byte{
		udevRule: []byte(system.GeneratedHeader + "\n" +
			`ACTION=="add", SUBSYSTEM=="block", ENV{ID_FS_LABEL}=="` + system.StickLabel + `", TAG+="systemd", ENV{SYSTEMD_WANTS}+="` + KeepUnit + "\"\n"),
		DefaultNetworkFile: []byte("# Every wired port asks for an address until the server has a network\n# configuration of its own, whose files come before this one.\n" +
			"[Match]\nType=ether\nKind=!*\n\n[Network]\nDHCP=yes\nIPv6AcceptRA=yes\nLinkLocalAddressing=ipv6\n\n[DHCPv4]\nUseDomains=yes\n"),
		sshDropIn:     []byte(system.GeneratedHeader + "\n[Service]\nExecStartPre=\nExecStartPre=/usr/bin/ssh-keygen -A\nExecStartPre=/usr/sbin/sshd -t\n"),
		journalDropIn: []byte(system.GeneratedHeader + "\n[Unit]\nConflicts=shutdown.target\nBefore=shutdown.target\n"),
	}
}
