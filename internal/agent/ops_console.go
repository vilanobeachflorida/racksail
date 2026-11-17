package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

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

func consoleScreenEffects(ConsoleScreenInput) []system.Effect {
	return []system.Effect{
		{Type: system.EffectFile, Action: "write", Target: motd.Path},
		{Type: system.EffectService, Action: "drop-in", Target: consoleUnit, Detail: path.Base(motd.ConsoleDropInPath)},
	}
}

// InstallConsoleScreen puts Racksail's status on the server's own screen and
// in the message SSH logins show, as the installer image does for the
// systems it installs.
var InstallConsoleScreen = Register(Def[ConsoleScreenInput, Result]{
	Name:    "InstallConsoleScreen",
	Summary: "Show Racksail's status on the console and at SSH logins",
	Description: "Writes /etc/update-motd.d/50-racksail, which adds Racksail's status to the message SSH logins show, and the drop-in " +
		"that runs the status screen and its menu on the first console in place of a login prompt, then restarts that console " +
		"when it runs. The other consoles keep their login prompts.",
	Local:   true,
	Effects: consoleScreenEffects,
	Run: func(ctx context.Context, env *Env, in ConsoleScreenInput) (Result, error) {
		sys := env.System
		dropIn := motd.ConsoleDropIn(in.Binary)
		name := strings.TrimSuffix(path.Base(motd.ConsoleDropInPath), ".conf")
		var effects []system.Effect
		if cur, err := sys.Files.ReadFile(ctx, motd.Path, 1<<20); err != nil || !bytes.Equal(cur, motd.Script) {
			effects = append(effects, consoleScreenEffects(in)[0])
		}
		if cur, err := sys.Files.ReadFile(ctx, motd.ConsoleDropInPath, 1<<20); err != nil || !bytes.Equal(cur, dropIn) {
			effects = append(effects, consoleScreenEffects(in)[1])
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if err := mkdirAll(ctx, sys.Files, path.Dir(motd.Path)); err != nil {
			return Result{}, err
		}
		if err := sys.Files.WriteFile(ctx, motd.Path, motd.Script, 0o755, system.Owner{}); err != nil {
			return Result{}, err
		}
		if err := sys.Units.WriteDropIn(ctx, consoleUnit, name, dropIn); err != nil {
			return Result{}, err
		}
		if err := sys.Units.DaemonReload(ctx); err != nil {
			return Result{}, err
		}
		// A console that isn't running, as on a machine without a screen,
		// starts with the drop-in when it next does.
		if st, err := sys.Units.Status(ctx, consoleUnit); err == nil && st.Active() {
			if err := sys.Units.Restart(ctx, consoleUnit); err != nil {
				return Result{}, err
			}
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
		"installer does once it has finished. The panel schedules reboots with ScheduleReboot instead.",
	Local: true,
	Effects: func(in PowerInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: in.Action, Target: "machine"}}
	},
	Run: func(ctx context.Context, env *Env, in PowerInput) (Result, error) {
		effect := system.Effect{Type: system.EffectService, Action: in.Action, Target: "machine"}
		if env.Check {
			return Changed(effect), nil
		}
		if _, err := env.System.Exec.Run(ctx, system.Command{Path: progSystemctl, Args: []string{in.Action}}); err != nil {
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

var uplinkFileName = regexp.MustCompile(`^90-racksail-installer-([a-z0-9][a-z0-9_.-]{0,62})\.(network|netdev)$`)

// UplinkInput is the server's uplink configuration.
type UplinkInput struct {
	// Files are the networkd files by name; those of the uplink that are
	// there and not listed are removed.
	Files map[string]string `json:"files" doc:"The uplink's networkd files by name, each starting with 90-racksail-installer-; the uplink's other files are removed"`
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
	return nil
}

// UplinkResult has the files the uplink had before, which put it back.
type UplinkResult struct {
	Result
	Previous map[string]string `json:"previous,omitempty" doc:"The uplink's files before the change, which put it back when it cut the server off"`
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
// menu, which keeps the files it returns to put the old one back.
var ApplyUplink = Register(Def[UplinkInput, UplinkResult]{
	Name:    "ApplyUplink",
	Summary: "Change the server's uplink from its console",
	Description: "Replaces the networkd files the installer wrote for the server's uplink, named 90-racksail-installer-*, and reloads " +
		"networkd. It returns the files from before, which the console applies again unless the person at it confirms that the " +
		"server can still be reached. The network module's own files are left alone and win where they configure the same port.",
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
		current, err := readUplink(ctx, sys)
		if err != nil {
			return UplinkResult{}, err
		}
		if maps.Equal(current, in.Files) {
			return UplinkResult{Previous: current}, nil
		}
		var effects []system.Effect
		for _, name := range slices.Sorted(maps.Keys(in.Files)) {
			if current[name] != in.Files[name] {
				effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "write", Target: path.Join(system.NetworkdDir, name)})
			}
		}
		for _, name := range slices.Sorted(maps.Keys(current)) {
			if _, keep := in.Files[name]; !keep {
				effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "remove", Target: path.Join(system.NetworkdDir, name)})
			}
		}
		if env.Check {
			return UplinkResult{Result: Changed(effects...), Previous: current}, nil
		}
		if err := mkdirAll(ctx, sys.Files, system.NetworkdDir); err != nil {
			return UplinkResult{}, err
		}
		for name := range current {
			if _, keep := in.Files[name]; !keep {
				if err := sys.Files.Remove(ctx, path.Join(system.NetworkdDir, name)); err != nil && !errors.Is(err, system.ErrNotFound) {
					return UplinkResult{}, err
				}
			}
		}
		for name, content := range in.Files {
			if err := sys.Files.WriteFile(ctx, path.Join(system.NetworkdDir, name), []byte(content), 0o644, system.Owner{}); err != nil {
				return UplinkResult{}, err
			}
		}
		if _, err := sys.Exec.Run(ctx, system.Command{Path: progNetworkctl, Args: []string{"reload"}}); err != nil {
			return UplinkResult{}, fmt.Errorf("reloading systemd-networkd: %w", err)
		}
		return UplinkResult{Result: Changed(effects...), Previous: current}, nil
	},
})
