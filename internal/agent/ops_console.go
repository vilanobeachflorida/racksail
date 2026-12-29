package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

// The operations of the installer's rescue mode and of the server's console
// menu. Like the installer's, they are local: only a caller in the agent's
// own process runs them, the installer image's installer or the console on
// the server's own screen, both of which run as root at the machine.

// Programs the console's operations run.
const (
	progUsermod    = "/usr/sbin/usermod"
	progNetworkctl = "/usr/bin/networkctl"
)

// MountInstalledInput says where an installed system's filesystem is.
type MountInstalledInput struct {
	Devices    []string                 `json:"devices" doc:"The devices of the installed system's Btrfs filesystem"`
	ESP        string                   `json:"esp,omitempty" doc:"The EFI system partition mounted at /boot/efi"`
	Subvolumes []system.SystemSubvolume `json:"subvolumes" doc:"The subvolumes, the root's first"`
}

// Validate implements Input.
func (in MountInstalledInput) Validate() error {
	return InstallTargetInput{Devices: in.Devices, ESP: in.ESP, Subvolumes: in.Subvolumes}.Validate()
}

func mountInstalledEffects(in MountInstalledInput) []system.Effect {
	return []system.Effect{{Type: system.EffectStorage, Action: "mount", Target: system.InstallTarget, Detail: strings.Join(in.Devices, ",")}}
}

// MountInstalledSystem mounts an installed system below the target for the
// installer's rescue mode, changing nothing on it.
var MountInstalledSystem = Register(Def[MountInstalledInput, Result]{
	Name:    "MountInstalledSystem",
	Summary: "Mount an installed system to repair it",
	Description: "Mounts the subvolumes of an installed Racksail system and its EFI system partition below /target, as they are, " +
		"so the installer's rescue mode can open a shell in it, reset the admin's password or repair its network. Subvolumes are " +
		"neither created nor removed; one that is missing is an error. Whatever was mounted below /target before is unmounted first.",
	Local:   true,
	Effects: mountInstalledEffects,
	Run: func(ctx context.Context, env *Env, in MountInstalledInput) (Result, error) {
		sys := env.System
		for _, d := range in.Devices {
			if err := checkFilesystem(ctx, sys, d, "btrfs"); err != nil {
				return Result{}, err
			}
		}
		if in.ESP != "" {
			if err := checkFilesystem(ctx, sys, in.ESP, "vfat"); err != nil {
				return Result{}, err
			}
		}
		effects := mountInstalledEffects(in)
		if env.Check {
			return Changed(effects...), nil
		}
		if _, err := releaseTarget(ctx, sys); err != nil {
			return Result{}, err
		}
		if err := mkdirAll(ctx, sys.Files, system.InstallTarget); err != nil {
			return Result{}, err
		}
		// The subvolumes are checked from the top of the filesystem first,
		// so a missing one is reported by name rather than by mount.
		top := system.Mount{Source: in.Devices[0], Target: system.InstallTarget, FSType: "btrfs", Options: []string{"subvolid=5", "ro"}}
		if err := sys.Mounts.Mount(ctx, top); err != nil {
			return Result{}, fmt.Errorf("mounting the top of %s: %w", in.Devices[0], err)
		}
		var missing []string
		for _, sv := range in.Subvolumes {
			if _, err := sys.Files.Stat(ctx, path.Join(system.InstallTarget, sv.Name)); err != nil {
				missing = append(missing, sv.Name)
			}
		}
		if err := sys.Mounts.Unmount(ctx, system.InstallTarget); err != nil {
			return Result{}, fmt.Errorf("unmounting the top of %s: %w", in.Devices[0], err)
		}
		if len(missing) > 0 {
			return Result{}, fmt.Errorf("the filesystem on %s has no %s, so it isn't a whole Racksail system: %w", in.Devices[0], strings.Join(missing, ", "), system.ErrNotFound)
		}
		for _, sv := range in.Subvolumes {
			mp := target(sv.Mount)
			if err := mkdirAll(ctx, sys.Files, mp); err != nil {
				return Result{}, err
			}
			if err := sys.Mounts.Mount(ctx, system.Mount{Source: in.Devices[0], Target: mp, FSType: "btrfs", Options: system.SubvolumeMountOptions(sv)}); err != nil {
				return Result{}, fmt.Errorf("mounting %s at %s: %w", sv.Name, mp, err)
			}
		}
		if in.ESP != "" {
			mp := target("/boot/efi")
			if err := mkdirAll(ctx, sys.Files, mp); err != nil {
				return Result{}, err
			}
			if err := sys.Mounts.Mount(ctx, system.Mount{Source: in.ESP, Target: mp, FSType: "vfat", Options: []string{"umask=0077"}}); err != nil {
				return Result{}, fmt.Errorf("mounting the EFI system partition: %w", err)
			}
		}
		return Changed(effects...), nil
	},
})

// TargetPasswordInput sets the password of a login of the system mounted at
// the target.
type TargetPasswordInput struct {
	Username     string `json:"username" doc:"The login whose password is set"`
	PasswordHash string `json:"passwordHash" doc:"A yescrypt or SHA-512 crypt hash of the new password, never the password"`
}

// Validate implements Input.
func (in TargetPasswordInput) Validate() error {
	if !loginName.MatchString(in.Username) || ReservedName(in.Username) {
		return fmt.Errorf("login name %q", in.Username)
	}
	if !cryptHash.MatchString(in.PasswordHash) {
		return errors.New("the password must be a yescrypt or SHA-512 crypt hash")
	}
	return nil
}

// SetTargetPassword sets an admin's password on an installed system mounted
// at the target, as the installer's rescue mode does for an admin who lost
// theirs.
var SetTargetPassword = Register(Def[TargetPasswordInput, Result]{
	Name:    "SetTargetPassword",
	Summary: "Set an admin's password on an installed system",
	Description: "Sets the password of a login of the system mounted at /target from its crypt hash with that system's own usermod, " +
		"which also unlocks it. The login must exist there; root and the system's own users can't be changed this way.",
	Local: true,
	Effects: func(in TargetPasswordInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "set-password", Target: in.Username}}
	},
	Run: func(ctx context.Context, env *Env, in TargetPasswordInput) (Result, error) {
		exists, err := hasUser(ctx, env.System, in.Username)
		if err != nil {
			return Result{}, err
		}
		if !exists {
			return Result{}, fmt.Errorf("the installed system has no login %s: %w", in.Username, system.ErrNotFound)
		}
		effect := system.Effect{Type: system.EffectUser, Action: "set-password", Target: in.Username}
		if env.Check {
			return Changed(effect), nil
		}
		if err := inTarget(ctx, env.System, progUsermod, "--password", in.PasswordHash, "--", in.Username); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// ConsoleScreenInput says where the server runs racksail from.
type ConsoleScreenInput struct {
	Binary string `json:"binary" doc:"Where the server keeps the racksail executable the status screen runs"`
}

// Validate implements Input.
func (in ConsoleScreenInput) Validate() error { return cleanAbs(in.Binary) }

// consoleUnit is the console whose login prompt the status screen replaces.
const consoleUnit = "getty@tty1.service"

// The effects of writing the login message's script and the console's
// drop-in.
var (
	motdEffect    = system.Effect{Type: system.EffectFile, Action: "write", Target: motd.Path}
	consoleEffect = system.Effect{Type: system.EffectService, Action: "drop-in", Target: consoleUnit, Detail: motd.ConsoleDropInPath}
)

func consoleScreenEffects(ConsoleScreenInput) []system.Effect {
	return []system.Effect{motdEffect, consoleEffect}
}

// consoleScreenFiles reads which of the login message's script and the
// console's drop-in differ from what this version writes. A file missing
// differs; one that can't be read is an error.
func consoleScreenFiles(ctx context.Context, f system.Files, dropIn []byte) (motdStale, dropInStale bool, err error) {
	for _, file := range []struct {
		path  string
		want  []byte
		stale *bool
	}{{motd.Path, motd.Script, &motdStale}, {motd.ConsoleDropInPath, dropIn, &dropInStale}} {
		cur, err := f.ReadFile(ctx, file.path, 1<<20)
		switch {
		case errors.Is(err, system.ErrNotFound):
			*file.stale = true
		case err != nil:
			return false, false, err
		default:
			*file.stale = !bytes.Equal(cur, file.want)
		}
	}
	return motdStale, dropInStale, nil
}

// writeConsoleScreen writes what is stale of the login message's script
// and the console's drop-in, and has systemd read a new drop-in.
func writeConsoleScreen(ctx context.Context, sys *system.Backend, motdStale bool, dropIn []byte) error {
	if motdStale {
		if err := mkdirAll(ctx, sys.Files, path.Dir(motd.Path)); err != nil {
			return err
		}
		if err := sys.Files.WriteFile(ctx, motd.Path, motd.Script, 0o755, system.Owner{}); err != nil {
			return err
		}
	}
	if dropIn == nil {
		return nil
	}
	if err := mkdirAll(ctx, sys.Files, path.Dir(motd.ConsoleDropInPath)); err != nil {
		return err
	}
	if err := sys.Files.WriteFile(ctx, motd.ConsoleDropInPath, dropIn, 0o644, system.Owner{}); err != nil {
		return err
	}
	return sys.Units.DaemonReload(ctx)
}

// InstallConsoleScreen puts Racksail's status on the server's own screen and
// in the message SSH logins show, as the installer image does for the
// systems it installs.
var InstallConsoleScreen = Register(Def[ConsoleScreenInput, Result]{
	Name:    "InstallConsoleScreen",
	Summary: "Show Racksail's status on the console and at SSH logins",
	Description: "Writes /etc/update-motd.d/50-racksail, which adds Racksail's status to the message SSH logins show, and the drop-in " +
		"in /usr/local/lib/systemd/system that runs the status screen and its menu on the first console in place of a login prompt, " +
		"then restarts that console when it runs and its drop-in changed. Drop-ins of the administrator's in /etc override it. " +
		"The other consoles keep their login prompts.",
	Local:   true,
	Effects: consoleScreenEffects,
	Run: func(ctx context.Context, env *Env, in ConsoleScreenInput) (Result, error) {
		sys := env.System
		dropIn := motd.ConsoleDropIn(in.Binary)
		motdStale, dropInStale, err := consoleScreenFiles(ctx, sys.Files, dropIn)
		if err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		if motdStale {
			effects = append(effects, motdEffect)
		}
		if dropInStale {
			effects = append(effects, consoleEffect)
		} else {
			dropIn = nil
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if err := writeConsoleScreen(ctx, sys, motdStale, dropIn); err != nil {
			return Result{}, err
		}
		// A console that isn't running, as on a machine without a screen,
		// starts with the drop-in when it next does.
		if dropIn != nil {
			if st, err := sys.Units.Status(ctx, consoleUnit); err == nil && st.Active() {
				if err := sys.Units.Restart(ctx, consoleUnit); err != nil {
					return Result{}, err
				}
			}
		}
		return Changed(effects...), nil
	},
})

// RefreshConsoleScreen brings the console's drop-in and the login message's
// script that an install put in place up to date with this version, as the
// console does each time it starts, so what an update changes in them
// reaches servers that update themselves.
var RefreshConsoleScreen = Register(Def[Empty, Result]{
	Name:    "RefreshConsoleScreen",
	Summary: "Bring the console's status screen up to date",
	Description: "Writes the first console's drop-in in /usr/local/lib/systemd/system and /etc/update-motd.d/50-racksail again where they are " +
		"and this version of Racksail writes them differently, the drop-in for the racksail binary it already runs, and has systemd " +
		"read the drop-in again; the console runs it when it next starts. Nothing is written where neither is, as on servers the " +
		"Debian package set up, whose drop-in the package updates, nor over a drop-in that doesn't run racksail console.",
	Local:   true,
	Effects: func(Empty) []system.Effect { return consoleScreenEffects(ConsoleScreenInput{}) },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		sys := env.System
		cur, err := sys.Files.ReadFile(ctx, motd.ConsoleDropInPath, 1<<20)
		if errors.Is(err, system.ErrNotFound) {
			return Unchanged(), nil
		}
		if err != nil {
			return Result{}, err
		}
		binary, ok := motd.ConsoleBinary(cur)
		if !ok {
			return Unchanged(), nil
		}
		dropIn := motd.ConsoleDropIn(binary)
		motdStale, dropInStale, err := consoleScreenFiles(ctx, sys.Files, dropIn)
		if err != nil {
			return Result{}, err
		}
		// An administrator who removed the login message's script keeps it
		// removed.
		if _, err := sys.Files.Stat(ctx, motd.Path); errors.Is(err, system.ErrNotFound) {
			motdStale = false
		}
		var effects []system.Effect
		if motdStale {
			effects = append(effects, motdEffect)
		}
		if dropInStale {
			effects = append(effects, consoleEffect)
		} else {
			dropIn = nil
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if err := writeConsoleScreen(ctx, sys, motdStale, dropIn); err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

// PowerInput says what to do with the machine.
type PowerInput struct {
	Action string `json:"action" enum:"reboot,poweroff" doc:"reboot restarts the machine; poweroff shuts it down"`
}

// Validate implements Input.
func (in PowerInput) Validate() error {
	if in.Action != "reboot" && in.Action != "poweroff" {
		return fmt.Errorf("action %q isn't reboot or poweroff", in.Action)
	}
	return nil
}

// PowerMachine restarts or shuts down the machine now, from the server's
// console menu or once the installer has finished.
var PowerMachine = Register(Def[PowerInput, Result]{
	Name:    "PowerMachine",
	Summary: "Restart or shut down the machine now",
	Description: "Asks systemd to restart or shut down the machine at once, as the console menu's Reboot and Shut down do and the " +
		"installer does once it has finished. The panel uses RestartServer, ShutDownServer and ScheduleReboot instead.",
	Local: true,
	Effects: func(in PowerInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: in.Action, Target: "machine"}}
	},
	Run: func(ctx context.Context, env *Env, in PowerInput) (Result, error) {
		effect := system.Effect{Type: system.EffectService, Action: in.Action, Target: "machine"}
		if env.Check {
			return Changed(effect), nil
		}
		_, err := env.System.Exec.Run(ctx, system.Command{Path: progSystemctl, Args: []string{in.Action}})
		// The shutdown systemctl asks for stops every service, whichever
		// runs systemctl among them, so systemd may terminate it before it
		// exits: the machine is going down as asked. One that runs out of
		// time is killed instead. Asking again while the same action is
		// under way, as the installer's other consoles do once the one
		// that installed has asked, is refused, with the machine already
		// doing what was asked.
		var exit *system.ExitError
		if errors.As(err, &exit) && (exit.Signal == syscall.SIGTERM ||
			strings.Contains(exit.Stderr, "Action "+in.Action+" already in progress")) {
			err = nil
		}
		if err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// UplinkPrefix starts the names of the networkd files the installer writes
// for the server's own uplink. They sort after the network module's
// 50-racksail-* files, so once the module configures the port its files win
// and it takes over what the installer's gave, and ApplyNetworkConfig, which
// only replaces its own, never removes them.
const UplinkPrefix = "90-racksail-installer-"

var uplinkFileName = lazyregexp.New(`^90-racksail-installer-([a-z0-9][a-z0-9_.-]{0,62})\.(network|netdev)$`)

// UplinkInput is the server's uplink configuration.
type UplinkInput struct {
	// Files are the networkd files by name; those of the uplink that are
	// there and not listed are removed.
	Files map[string]string `json:"files" doc:"The uplink's networkd files by name, each starting with 90-racksail-installer-; the uplink's other files are removed"`
	// ConfirmWithin applies the change on probation: unless ConfirmUplink
	// is called within this many seconds, the previous files come back.
	ConfirmWithin int `json:"confirmWithin,omitempty" doc:"Seconds to wait for ConfirmUplink before the previous files come back on their own; zero keeps the change without asking"`
	// By and Summary describe the change while it waits, and By the
	// events of how it ended.
	By      string `json:"by,omitempty" doc:"The admin making the change at the console, by their login"`
	Summary string `json:"summary,omitempty" doc:"What the change is, in a few words, as the console shows it while it waits"`
}

// Validate implements Input.
func (in UplinkInput) Validate() error {
	// None at all puts back an uplink the installer didn't configure.
	if len(in.Files) > 8 {
		return errors.New("give at most 8 files")
	}
	for name, content := range in.Files {
		m := uplinkFileName.FindStringSubmatch(name)
		if m == nil {
			return fmt.Errorf("networkd file %q must be named %s<name>.network or .netdev", name, UplinkPrefix)
		}
		// The installer's files hold what the network module's do, so the
		// same check reads them.
		if err := system.CheckNetworkdFile(system.NetworkdFileName(m[1], m[2]), []byte(content)); err != nil {
			return err
		}
	}
	if in.ConfirmWithin < 0 || in.ConfirmWithin > 3600 {
		return errors.New("confirmWithin must be between 0 and 3600 seconds")
	}
	if in.By != "" && (!loginName.MatchString(in.By) || len(in.By) > 64) {
		return fmt.Errorf("login name %q", in.By)
	}
	if len(in.Summary) > 200 || strings.ContainsFunc(in.Summary, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return errors.New("the summary must be one line of at most 200 bytes")
	}
	return nil
}

// UplinkResult has the files the uplink had before and, for a change on
// probation, the change waiting to be kept.
type UplinkResult struct {
	Result
	Previous map[string]string `json:"previous,omitempty" doc:"The uplink's files before the change"`
	Pending  *UplinkChange     `json:"pending,omitempty" doc:"The change waiting to be kept, when confirmWithin was given, or when the files were in place already and still wait"`
}

// readUplink reads the installer's uplink files.
func readUplink(ctx context.Context, sys *system.Backend) (map[string]string, error) {
	entries, err := sys.Files.ReadDir(ctx, system.NetworkdDir)
	if errors.Is(err, system.ErrNotFound) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range entries {
		name := path.Base(e.Path)
		if !uplinkFileName.MatchString(name) {
			continue
		}
		data, err := sys.Files.ReadFile(ctx, path.Join(system.NetworkdDir, name), 1<<20)
		if err != nil {
			return nil, err
		}
		out[name] = string(data)
	}
	return out, nil
}

// ApplyUplink replaces the server's uplink configuration from the console
// menu, on probation: unless the admin keeps the change in time, the agent
// puts the previous files back on its own.
var ApplyUplink = Register(Def[UplinkInput, UplinkResult]{
	Name:    "ApplyUplink",
	Summary: "Change the server's uplink from its console",
	Description: "Replaces the networkd files the installer wrote for the server's uplink, named 90-racksail-installer-*, and reloads " +
		"networkd. With confirmWithin the previous files are kept in the agent's state first and come back on their own unless " +
		"ConfirmUplink is called in time, whatever becomes of the console; while such a change waits, another is refused. The " +
		"network module's own files are left alone and win where they configure the same port.",
	Local: true,
	Effects: func(in UplinkInput) []system.Effect {
		var out []system.Effect
		for _, name := range slices.Sorted(maps.Keys(in.Files)) {
			out = append(out, system.Effect{Type: system.EffectNetwork, Action: "write", Target: path.Join(system.NetworkdDir, name)})
		}
		return out
	},
	Run: func(ctx context.Context, env *Env, in UplinkInput) (UplinkResult, error) {
		sys := env.System
		if env.Check || env.Runtime == nil {
			current, err := readUplink(ctx, sys)
			if err != nil {
				return UplinkResult{}, err
			}
			switch {
			case maps.Equal(current, in.Files):
				return UplinkResult{Previous: current}, nil
			case env.Check:
				return UplinkResult{Result: Changed(uplinkEffects(current, in.Files)...), Previous: current}, nil
			case in.ConfirmWithin > 0:
				return UplinkResult{}, errNoRuntime
			}
			if err := writeUplink(ctx, sys, current, in.Files); err != nil {
				return UplinkResult{}, err
			}
			return UplinkResult{Result: Changed(uplinkEffects(current, in.Files)...), Previous: current}, nil
		}
		return env.Runtime.applyUplink(ctx, in, time.Duration(in.ConfirmWithin)*time.Second)
	},
})

// UplinkTokenInput names a change to the uplink waiting to be kept.
type UplinkTokenInput struct {
	Token string `json:"token" doc:"The token ApplyUplink returned"`
}

// Validate implements Input.
func (in UplinkTokenInput) Validate() error {
	if !tokenPattern.MatchString(in.Token) {
		return errors.New("the token isn't one ApplyUplink returns")
	}
	return nil
}

func uplinkEndEffect(action string) []system.Effect {
	return []system.Effect{{Type: system.EffectNetwork, Action: action, Target: "uplink"}}
}

// ConfirmUplink keeps a change to the uplink, so its previous files don't
// come back.
var ConfirmUplink = Register(Def[UplinkTokenInput, Result]{
	Name:    "ConfirmUplink",
	Summary: "Keep a change to the server's uplink",
	Description: "Keeps a change ApplyUplink made with confirmWithin, once the admin at the console has checked the server can still be " +
		"reached. Keeping the same change again changes nothing; one whose time ran out, or a token when no change waits, is a conflict.",
	Local:   true,
	Effects: func(UplinkTokenInput) []system.Effect { return uplinkEndEffect("confirm") },
	Run: func(ctx context.Context, env *Env, in UplinkTokenInput) (Result, error) {
		if env.Runtime == nil {
			return Result{}, errNoRuntime
		}
		kept, err := env.Runtime.confirmUplink(ctx, in.Token, env.Check)
		if err != nil || !kept {
			return Unchanged(), err
		}
		return Changed(uplinkEndEffect("confirm")...), nil
	},
})

// RollBackUplink puts the previous files back now, rather than when the
// time to keep the change runs out.
var RollBackUplink = Register(Def[UplinkTokenInput, Result]{
	Name:    "RollBackUplink",
	Summary: "Undo a change to the server's uplink now",
	Description: "Puts back the uplink's files from before a change ApplyUplink made with confirmWithin, without waiting for its time to " +
		"run out. A change that came back already changes nothing; one that was kept, or a token when no change waits, is a conflict.",
	Local:   true,
	Effects: func(UplinkTokenInput) []system.Effect { return uplinkEndEffect("roll-back") },
	Run: func(ctx context.Context, env *Env, in UplinkTokenInput) (Result, error) {
		if env.Runtime == nil {
			return Result{}, errNoRuntime
		}
		done, err := env.Runtime.rollBackUplinkNow(ctx, in.Token, env.Check)
		if err != nil || !done {
			return Unchanged(), err
		}
		return Changed(uplinkEndEffect("roll-back")...), nil
	},
})

// GetUplinkChange reports a change to the uplink waiting to be kept, and
// how the last one ended.
var GetUplinkChange = Register(Def[Empty, UplinkStatus]{
	Name:    "GetUplinkChange",
	Summary: "Report a change to the server's uplink waiting to be kept",
	Description: "Says which change to the uplink made at the console waits to be kept, by whom and until when, and how the last one " +
		"that waited ended, so a console started again can offer to keep it.",
	Local:    true,
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (UplinkStatus, error) {
		if env.Runtime == nil {
			return UplinkStatus{}, errNoRuntime
		}
		return env.Runtime.uplinkStatus(ctx)
	},
})
