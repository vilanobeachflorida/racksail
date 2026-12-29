package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// UpgradeInput asks for package upgrades.
type UpgradeInput struct {
	// Full also takes upgrades that add or remove packages, such as a new
	// kernel.
	Full bool `json:"full,omitempty" doc:"Also take upgrades that add or remove packages, such as a new kernel"`
	// Snapshot labels read-only snapshots of the system's subvolumes taken
	// before anything is upgraded, so a bad upgrade can be rolled back.
	Snapshot string `json:"snapshot,omitempty" doc:"Take read-only snapshots of the system first, under this label"`
}

// Validate implements Input.
func (in UpgradeInput) Validate() error {
	if in.Snapshot != "" && !snapshotLabelPattern.MatchString(in.Snapshot) {
		return fmt.Errorf("label %q must be lowercase letters, digits and underscores, starting with a letter", in.Snapshot)
	}
	return nil
}

// UpgradeResult is what an upgrade did.
type UpgradeResult struct {
	Result
	Snapshots []Snapshot `json:"snapshots,omitempty" doc:"Snapshots taken first"`
	// Unprotected system paths aren't on Btrfs, so no snapshot covers them.
	Unprotected []string `json:"unprotected,omitempty"`
}

// systemPaths are what an upgrade changes: the subvolumes holding them are
// snapshotted first.
var systemPaths = []string{"/", "/etc", "/usr", "/var/lib"}

// UpgradePackages installs available updates, leaving held packages alone.
var UpgradePackages = Register(Def[UpgradeInput, UpgradeResult]{
	Name:    "UpgradePackages",
	Summary: "Upgrade packages",
	Description: "Installs every available update that isn't held, after read-only snapshots of the system when a label is given. " +
		"In check mode it lists the updates with their versions and download sizes.",
	Effects: func(UpgradeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectPackage, Action: "upgrade", Target: "apt"}}
	},
	Run: func(ctx context.Context, env *Env, in UpgradeInput) (UpgradeResult, error) {
		pk := env.System.Packages
		ups, err := pk.Upgradable(ctx, in.Full)
		if err != nil {
			return UpgradeResult{}, err
		}
		held, err := pk.Held(ctx)
		if err != nil {
			return UpgradeResult{}, err
		}
		var effects []system.Effect
		for _, p := range ups {
			if slices.Contains(held, p.Name) {
				continue
			}
			effects = append(effects, system.Effect{
				Type: system.EffectPackage, Action: "upgrade", Target: p.Name, Detail: p.Version,
				Source: p.Origin, DownloadBytes: p.DownloadBytes,
			})
		}
		if len(effects) == 0 {
			return UpgradeResult{Result: Unchanged()}, nil
		}
		var out UpgradeResult
		if in.Snapshot != "" {
			snaps, err := SnapshotPaths.def.Run(ctx, env, SnapshotPathsInput{Paths: systemPaths, Label: in.Snapshot})
			if err != nil {
				return out, fmt.Errorf("snapshotting the system before upgrading: %w", err)
			}
			out.Snapshots, out.Unprotected = snaps.Snapshots, snaps.Unprotected
			effects = append(snaps.Effects, effects...)
		}
		out.Result = Changed(effects...)
		if env.Check {
			return out, nil
		}
		return out, pk.Upgrade(ctx, in.Full)
	},
})

// fileChange is a file an operation keeps in a fixed place.
type fileChange struct {
	path    string
	content []byte
}

// syncFiles writes the files that differ, creating their directories, and
// returns what changed. In check mode it only reports.
func syncFiles(ctx context.Context, env *Env, files []fileChange) ([]system.Effect, error) {
	f := env.System.Files
	var effects []system.Effect
	for _, fc := range files {
		current, err := f.ReadFile(ctx, fc.path, 1<<20)
		if err == nil && bytes.Equal(current, fc.content) {
			continue
		}
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return nil, err
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: fc.path})
		if env.Check {
			continue
		}
		if err := mkdirParents(ctx, f, fc.path); err != nil {
			return nil, err
		}
		if err := f.WriteFile(ctx, fc.path, fc.content, 0o644, system.Owner{}); err != nil {
			return nil, err
		}
	}
	return effects, nil
}

// mkdirParents creates the missing directories above p, owned by root.
func mkdirParents(ctx context.Context, f system.Files, p string) error {
	var missing []string
	for d := path.Dir(p); d != "/"; d = path.Dir(d) {
		if _, err := f.Stat(ctx, d); err == nil {
			break
		} else if !errors.Is(err, system.ErrNotFound) {
			return err
		}
		missing = append([]string{d}, missing...)
	}
	for _, d := range missing {
		if err := f.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
	}
	return nil
}

// ensurePackage installs a package when it's missing.
func ensurePackage(ctx context.Context, env *Env, name string) ([]system.Effect, error) {
	installed, err := env.System.Packages.Installed(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(installed) > 0 {
		return nil, nil
	}
	pk := env.System.Packages
	fresh := env.Check
	var candidates []system.Package
	err = withFreshLists(ctx, pk, &fresh, func() (err error) {
		candidates, err = pk.Candidates(ctx, name)
		return err
	})
	if err != nil {
		return nil, err
	}
	effects := packageEffects(candidates)
	if env.Check {
		return effects, nil
	}
	return effects, withFreshLists(ctx, pk, &fresh, func() error { return pk.Install(ctx, system.PackageRequest{Name: name}) })
}

// ConfigureUpdatesInput configures automatic updates.
type ConfigureUpdatesInput struct {
	Updates system.UnattendedUpgrades `json:"updates"`
}

// Validate implements Input.
func (in ConfigureUpdatesInput) Validate() error {
	_, err := in.Updates.Render()
	return err
}

// ConfigureUpdates sets up unattended upgrades: Debian's security updates
// always, point releases and vendor origins when asked, never held
// packages, and reboots only when allowed.
var ConfigureUpdates = Register(Def[ConfigureUpdatesInput, Result]{
	Name:        "ConfigureUpdates",
	Summary:     "Configure automatic security updates",
	Description: "Installs unattended-upgrades when it's needed and writes its settings: which origins are upgraded automatically, which packages never are, and whether and when the server may reboot for an update.",
	Effects: func(in ConfigureUpdatesInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: system.UnattendedConfigFile}}
	},
	Run: func(ctx context.Context, env *Env, in ConfigureUpdatesInput) (Result, error) {
		rendered, err := in.Updates.Render()
		if err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		if in.Updates.Enabled {
			pkg, err := ensurePackage(ctx, env, system.UnattendedPackage)
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, pkg...)
		}
		var files []fileChange
		for _, p := range slices.Sorted(maps.Keys(rendered)) {
			files = append(files, fileChange{p, rendered[p]})
		}
		written, err := syncFiles(ctx, env, files)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, written...)
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// KernelDefaultsInput applies Racksail's kernel and network defaults.
type KernelDefaultsInput struct {
	// Zram turns on compressed swap in memory.
	Zram       bool              `json:"zram" doc:"Use compressed swap in memory"`
	ZramConfig system.ZramConfig `json:"zramConfig,omitzero"`
	// Overrides replace or add parameters, within what Racksail tunes.
	Overrides map[string]string `json:"overrides,omitempty" doc:"Kernel parameters to set differently"`
}

// Validate implements Input.
func (in KernelDefaultsInput) Validate() error {
	for k, v := range in.Overrides {
		if err := checkTunable(k, v); err != nil {
			return err
		}
	}
	if in.Zram {
		if _, err := in.ZramConfig.Render(); err != nil {
			return err
		}
	}
	return nil
}

func checkTunable(k, v string) error { return system.CheckSysctl(k, v) }

// zramUnit is the service zram-generator makes for the first device.
const zramUnit = "systemd-zram-setup@zram0.service"

// ApplyKernelDefaults applies BBR with fq, connection and buffer limits
// sized to the memory, and zram swap, now and at every boot.
var ApplyKernelDefaults = Register(Def[KernelDefaultsInput, Result]{
	Name:    "ApplyKernelDefaults",
	Summary: "Apply kernel and network defaults",
	Description: "Sets BBR congestion control with the fq scheduler, larger accept queues and buffers, a connection tracking table sized to the memory, " +
		"hardened routing defaults and more inotify watches, now and at boot, and sets up compressed swap in memory with zram when asked.",
	Effects: func(in KernelDefaultsInput) []system.Effect {
		return []system.Effect{{Type: system.EffectKernel, Action: "tune", Target: system.KernelSysctlFile}}
	},
	Run: func(ctx context.Context, env *Env, in KernelDefaultsInput) (Result, error) {
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return Result{}, err
		}
		values := system.KernelDefaults(facts.MemoryBytes, in.Zram)
		maps.Copy(values, in.Overrides)
		sysctlFile, err := system.RenderSysctl(values)
		if err != nil {
			return Result{}, err
		}
		modules, err := system.RenderModulesLoad(system.KernelModules)
		if err != nil {
			return Result{}, err
		}
		units := env.System.Units
		st, err := units.Status(ctx, zramUnit)
		on := err == nil && st.Active()
		files := []fileChange{{system.KernelSysctlFile, sysctlFile}, {system.ModulesLoadFile, modules}}
		if in.Zram {
			zram, err := in.ZramConfig.Render()
			if err != nil {
				return Result{}, err
			}
			files = append(files, fileChange{system.ZramGeneratorFile, zram})
		}
		effects, err := syncFiles(ctx, env, files)
		if err != nil {
			return Result{}, err
		}
		zramChanged := slices.ContainsFunc(effects, func(e system.Effect) bool { return e.Target == system.ZramGeneratorFile })
		if in.Zram {
			// Once the package is there, any service that starts brings the
			// swap up, with the settings it finds. So those come first.
			pkg, err := ensurePackage(ctx, env, system.ZramPackage)
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, pkg...)
			zramChanged = zramChanged || len(pkg) > 0
		} else if _, err := env.System.Files.Stat(ctx, system.ZramGeneratorFile); err == nil {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: system.ZramGeneratorFile})
			zramChanged = true
			if !env.Check {
				if err := env.System.Files.Remove(ctx, system.ZramGeneratorFile); err != nil {
					return Result{}, err
				}
			}
		}
		for _, k := range slices.Sorted(maps.Keys(values)) {
			cur, err := env.System.Sysctl.Get(ctx, k)
			if err == nil && cur == values[k] {
				continue
			}
			if err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
			effects = append(effects, system.Effect{Type: system.EffectKernel, Action: "set", Target: k, Detail: values[k]})
			if env.Check {
				continue
			}
			// A parameter of a module that isn't loaded yet, such as
			// connection tracking before the firewall is up, takes effect
			// at the next boot from the file.
			if err := env.System.Sysctl.Set(ctx, k, values[k]); err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
		}
		if zramChanged && !env.Check {
			if in.Zram && on {
				// It takes its new size when it is set up again. A restart
				// starts the swap once for each of its device's names, which
				// systemd refuses as too many when it only just came up.
				if err := units.Stop(ctx, zramUnit); err != nil {
					return Result{}, err
				}
			}
			if err := units.DaemonReload(ctx); err != nil {
				return Result{}, err
			}
			if in.Zram {
				// The swap may be coming up already. Stopping it in the middle
				// of that would leave the device half made, which no later try
				// gets past, while a start waits for the one under way.
				if err := units.Start(ctx, zramUnit); err != nil {
					return Result{}, err
				}
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "start", Target: zramUnit})
			} else if on {
				if err := units.Stop(ctx, zramUnit); err != nil {
					return Result{}, err
				}
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: zramUnit})
			}
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// TimeSyncInput configures the clock.
type TimeSyncInput struct {
	Sync system.TimeSync `json:"sync,omitzero"`
}

// Validate implements Input.
func (in TimeSyncInput) Validate() error {
	_, err := in.Sync.Render()
	return err
}

const (
	progTimedatectl = "/usr/bin/timedatectl"
	timesyncdUnit   = "systemd-timesyncd.service"
)

// ConfigureTimeSync keeps the clock synchronized with NTP and on UTC, as
// every Racksail server runs.
var ConfigureTimeSync = Register(Def[TimeSyncInput, Result]{
	Name:        "ConfigureTimeSync",
	Summary:     "Synchronize the clock on UTC",
	Description: "Sets the time zone to UTC, configures systemd-timesyncd with the given NTP servers or Debian's pool, and keeps it running.",
	Effects: func(TimeSyncInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "configure", Target: timesyncdUnit}}
	},
	Run: func(ctx context.Context, env *Env, in TimeSyncInput) (Result, error) {
		var effects []system.Effect
		pkg, err := ensurePackage(ctx, env, system.TimeSyncPackage)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, pkg...)
		conf, err := in.Sync.Render()
		if err != nil {
			return Result{}, err
		}
		written, err := syncFiles(ctx, env, []fileChange{{system.TimesyncdDropIn, conf}})
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, written...)
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return Result{}, err
		}
		if facts.Timezone != "UTC" && facts.Timezone != "Etc/UTC" {
			effects = append(effects, system.Effect{Type: system.EffectKernel, Action: "timezone", Target: "UTC", Detail: "was " + facts.Timezone})
			if !env.Check {
				if _, err := env.System.Exec.Run(ctx, system.Command{Path: progTimedatectl, Args: []string{"set-timezone", "UTC"}}); err != nil {
					return Result{}, err
				}
			}
		}
		st, err := env.System.Units.Status(ctx, timesyncdUnit)
		if err != nil {
			return Result{}, err
		}
		if len(written) > 0 || !st.Active() || st.UnitFileState != "enabled" {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: timesyncdUnit})
			if !env.Check {
				if err := env.System.Units.Enable(ctx, timesyncdUnit); err != nil {
					return Result{}, err
				}
				if err := env.System.Units.Restart(ctx, timesyncdUnit); err != nil {
					return Result{}, err
				}
			}
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// Reboot units: a timer that starts a service that reboots, once nothing on
// the server would be left half done.
const (
	rebootTimer   = "racksail-reboot.timer"
	rebootService = "racksail-reboot.service"
	rebootFlag    = "/run/reboot-required"
)

// RebootInfo says whether the server should reboot and whether it will.
type RebootInfo struct {
	Required bool     `json:"required"`
	Reasons  []string `json:"reasons,omitempty"`
	// Helps is false for a server that was restarted since and starts an
	// older kernel all the same, as one whose boot menu is set to it does.
	Helps bool `json:"helps,omitempty" doc:"Whether a restart would do it, since the server hasn't had one since it was needed"`
	// Running is the kernel running now and Newest the newest installed.
	Running   string     `json:"running"`
	Newest    string     `json:"newest,omitempty"`
	Scheduled *time.Time `json:"scheduled,omitempty" doc:"When the scheduled reboot happens"`
}

// RebootStatus reports whether a reboot is needed, for example for a new
// kernel, and when one is scheduled.
var RebootStatus = Register(Def[Empty, RebootInfo]{
	Name:     "RebootStatus",
	Summary:  "Report whether the server needs a reboot",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (RebootInfo, error) {
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return RebootInfo{}, err
		}
		info := RebootInfo{Running: facts.Kernel}
		entries, err := env.System.Files.ReadDir(ctx, "/boot")
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return info, err
		}
		for _, e := range entries {
			release, ok := strings.CutPrefix(path.Base(e.Path), "vmlinuz-")
			if ok && compareReleases(release, info.Newest) > 0 {
				info.Newest = release
			}
		}
		if info.Newest != "" && info.Newest != info.Running {
			info.Required = true
			info.Reasons = append(info.Reasons, "kernel "+info.Newest+" is installed")
			// A package's own files are as old as the package, and what is
			// made from them as they are installed is new.
			for _, e := range entries {
				switch path.Base(e.Path) {
				case "vmlinuz-" + info.Newest, "initrd.img-" + info.Newest:
					info.Helps = info.Helps || e.ModTime.After(facts.BootTime)
				}
			}
		}
		if _, err := env.System.Files.Stat(ctx, rebootFlag); err == nil {
			info.Required, info.Helps = true, true
			info.Reasons = append(info.Reasons, "an update asked for a reboot")
		}
		next, needed, err := usb.Next(ctx, env.System.Files)
		if err != nil {
			return info, err
		}
		if needed {
			info.Required, info.Helps = true, true
			info.Reasons = append(info.Reasons, "the image "+next+" is on the USB stick")
		}
		if st, err := env.System.Units.Status(ctx, rebootTimer); err == nil && underWay(st) {
			if content, err := env.System.Units.ReadUnit(ctx, rebootTimer); err == nil {
				if at, ok := scheduledTime(content); ok {
					info.Scheduled = &at
				}
			}
		}
		return info, nil
	},
})

// compareReleases orders kernel releases such as 6.12.48+deb13-amd64 by
// their numbers.
func compareReleases(a, b string) int {
	digits := func(s string) []int {
		var out []int
		for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
			n, _ := strconv.Atoi(part)
			out = append(out, n)
		}
		return out
	}
	return slices.Compare(digits(a), digits(b))
}

const calendarLayout = "2006-01-02 15:04:05"

func scheduledTime(timer []byte) (time.Time, bool) {
	for _, line := range strings.Split(string(timer), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "OnCalendar="); ok {
			t, err := time.Parse(calendarLayout, strings.TrimSuffix(v, " UTC"))
			return t.UTC(), err == nil
		}
	}
	return time.Time{}, false
}

// ScheduleRebootInput schedules a reboot.
type ScheduleRebootInput struct {
	At time.Time `json:"at" doc:"When to reboot"`
}

// Validate implements Input.
func (in ScheduleRebootInput) Validate() error {
	// A timer for a time that has passed would never fire.
	now := time.Now()
	if in.At.Before(now) || in.At.After(now.Add(31*24*time.Hour)) {
		return fmt.Errorf("a reboot can be scheduled from now up to 31 days ahead")
	}
	return nil
}

// ScheduleReboot reboots the server at a time, such as the maintenance
// window after a kernel update. Scheduling again moves the reboot.
var ScheduleReboot = Register(Def[ScheduleRebootInput, Result]{
	Name:    "ScheduleReboot",
	Summary: "Schedule a reboot",
	Description: "Restarts the server at a time. While apt or dpkg changes packages then, a new Racksail or a new system image has yet to prove that it works, or the USB " +
		"stick the server runs from isn't plugged in, the restart waits until that is over, for two hours at most. Scheduling again moves the restart.",
	Effects: func(in ScheduleRebootInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "schedule-reboot", Target: rebootTimer, Detail: in.At.UTC().Format(time.RFC3339)}}
	},
	Run: func(ctx context.Context, env *Env, in ScheduleRebootInput) (Result, error) {
		units := env.System.Units
		timer, err := system.TimerSpec{
			Description: "Racksail scheduled reboot",
			OnCalendar:  []string{in.At.UTC().Format(calendarLayout) + " UTC"},
			Accuracy:    time.Second,
			Once:        true,
			Unit:        rebootService,
		}.Render()
		if err != nil {
			return Result{}, err
		}
		var svc system.UnitFile
		svc.Section("Unit").Add("Description", "Racksail scheduled reboot")
		reboot := progSystemctl + " reboot"
		if racksail := system.FindRacksail(ctx, env.System.Files); racksail != "" {
			reboot = racksail + " update reboot"
		}
		svc.Section("Service").Add("Type", "oneshot").Add("ExecStart", reboot)
		service, err := svc.Render()
		if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectService, Action: "schedule-reboot", Target: rebootTimer, Detail: in.At.UTC().Format(time.RFC3339)}
		current, err := units.ReadUnit(ctx, rebootTimer)
		runs, serviceErr := units.ReadUnit(ctx, rebootService)
		if err == nil && serviceErr == nil && bytes.Equal(current, timer) && bytes.Equal(runs, service) {
			if st, err := units.Status(ctx, rebootTimer); err == nil && underWay(st) {
				return Unchanged(), nil
			}
		}
		if env.Check {
			return Changed(effect), nil
		}
		// One that waits for something to be done would go on by the old time.
		if st, err := units.Status(ctx, rebootService); err == nil && underWay(st) {
			if err := units.Stop(ctx, rebootService); err != nil {
				return Result{}, err
			}
		}
		if err := units.WriteUnit(ctx, rebootService, service); err != nil {
			return Result{}, err
		}
		if err := units.WriteUnit(ctx, rebootTimer, timer); err != nil {
			return Result{}, err
		}
		if err := units.DaemonReload(ctx); err != nil {
			return Result{}, err
		}
		return Changed(effect), units.Restart(ctx, rebootTimer)
	},
})

// CancelReboot cancels a scheduled reboot.
var CancelReboot = Register(Def[Empty, Result]{
	Name:    "CancelReboot",
	Summary: "Cancel a scheduled reboot",
	Effects: func(Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "cancel-reboot", Target: rebootTimer}}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		units := env.System.Units
		if _, err := units.ReadUnit(ctx, rebootTimer); errors.Is(err, system.ErrNotFound) {
			return Unchanged(), nil
		} else if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectService, Action: "cancel-reboot", Target: rebootTimer}
		if env.Check {
			return Changed(effect), nil
		}
		// The service runs while the reboot waits for something to be done.
		for _, u := range []string{rebootTimer, rebootService} {
			if st, err := units.Status(ctx, u); err == nil && (st.Active() || underWay(st)) {
				if err := units.Stop(ctx, u); err != nil {
					return Result{}, err
				}
			}
		}
		for _, u := range []string{rebootTimer, rebootService} {
			if err := units.RemoveUnit(ctx, u); err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
		}
		return Changed(effect), units.DaemonReload(ctx)
	},
})
