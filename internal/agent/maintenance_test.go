package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func TestUpgradesSnapshotFirstAndSkipHeldPackages(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	facts, err := b.Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.OfferUpgrade("sudo", "1.9.17-1")
	m.OfferUpgrade("linux-image-"+facts.Arch, "6.12.57-1")
	if _, err := UpdatePackageIndex.Call(ctx, c, Empty{}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	list, err := UpgradablePackages.Call(ctx, c, UpgradableInput{Full: true}, CallOptions{})
	if err != nil || len(list.Packages) == 0 {
		t.Fatalf("the simulated server should have updates: %+v, %v", list, err)
	}
	// A plain upgrade keeps the new kernel back, and its preview says so.
	plain, err := UpgradablePackages.Call(ctx, c, UpgradableInput{}, CallOptions{})
	if err != nil || len(plain.Packages) != len(list.Packages)-1 {
		t.Errorf("plain upgrades = %+v, full %+v, %v", plain.Packages, list.Packages, err)
	}
	preview, err := UpgradePackages.Call(ctx, c, UpgradeInput{}, CallOptions{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range preview.Effects {
		if strings.HasPrefix(e.Target, "linux-image-") {
			t.Errorf("a plain upgrade's preview lists the kernel it keeps back: %+v", e)
		}
	}
	// A package someone held with apt-mark stays at its version.
	held := "sudo"
	if err := m.HoldPackages(held); err != nil {
		t.Fatal(err)
	}

	check, err := UpgradePackages.Call(ctx, c, UpgradeInput{Full: true, Snapshot: "upgrade_1"}, CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Fatalf("check = %+v, %v", check, err)
	}
	for _, e := range check.Effects {
		if e.Target == held {
			t.Errorf("a held package would be upgraded: %+v", e)
		}
	}
	if len(check.Snapshots) == 0 || check.Effects[0].Action != "snapshot" {
		t.Errorf("the check should list the snapshot first: %+v", check)
	}

	res, err := UpgradePackages.Call(ctx, c, UpgradeInput{Full: true, Snapshot: "upgrade_1"}, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("upgrade = %+v, %v", res, err)
	}
	for _, s := range res.Snapshots {
		// The system's own subvolumes are snapshotted where only the agent
		// reaches them.
		dir := SnapshotDir
		if checkRead(s.Source) != nil {
			dir = SystemSnapshotDir
		}
		if !strings.HasPrefix(s.Path, dir+"/upgrade_1/") {
			t.Errorf("snapshot %s of %s isn't under the label in %s", s.Path, s.Source, dir)
		}
		if _, err := b.Files.Stat(ctx, s.Path); err != nil {
			t.Errorf("snapshot %s wasn't taken: %v", s.Path, err)
		}
	}
	after, _ := UpgradablePackages.Call(ctx, c, UpgradableInput{Full: true}, CallOptions{})
	if len(after.Packages) != 1 || after.Packages[0].Name != held {
		t.Errorf("only the held package should be left: %+v", after.Packages)
	}
	if _, err := UpgradePackages.Call(ctx, c, UpgradeInput{Snapshot: "Not A Label"}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a bad label: %v", err)
	}

	// The full upgrade brought a new kernel, so the server wants a reboot.
	status, err := RebootStatus.Call(ctx, c, Empty{}, CallOptions{})
	if err != nil || !status.Required || status.Newest == status.Running || len(status.Reasons) == 0 {
		t.Fatalf("reboot status = %+v, %v", status, err)
	}
	at := time.Now().Add(2 * time.Hour).Truncate(time.Second).UTC()
	if res, err := ScheduleReboot.Call(ctx, c, ScheduleRebootInput{At: at}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("schedule = %+v, %v", res, err)
	}
	if res, _ := ScheduleReboot.Call(ctx, c, ScheduleRebootInput{At: at}, CallOptions{}); res.Changed {
		t.Error("scheduling the same reboot again changes nothing")
	}
	status, _ = RebootStatus.Call(ctx, c, Empty{}, CallOptions{})
	if status.Scheduled == nil || !status.Scheduled.Equal(at) || !status.Helps {
		t.Errorf("scheduled = %v, want %v; helps %v", status.Scheduled, at, status.Helps)
	}
	// Racksail restarts the server itself then, since something may be under
	// way that a restart would break into.
	if unit, err := b.Units.ReadUnit(ctx, rebootService); err != nil || !strings.Contains(string(unit), "ExecStart="+system.PackagedRacksail+" update reboot\n") {
		t.Errorf("the reboot runs %s (%v)", unit, err)
	}
	// Once its time has come and gone the server isn't said to restart any
	// more.
	if timer, err := b.Units.ReadUnit(ctx, rebootTimer); err != nil || !strings.Contains(string(timer), "\nRemainAfterElapse=no\n") {
		t.Errorf("the reboot's timer is %s (%v)", timer, err)
	}
	if _, err := ScheduleReboot.Call(ctx, c, ScheduleRebootInput{At: time.Now().Add(-time.Minute)}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a time in the past: %v", err)
	}
	if res, err := CancelReboot.Call(ctx, c, Empty{}, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("cancel = %+v, %v", res, err)
	}
	if res, _ := CancelReboot.Call(ctx, c, Empty{}, CallOptions{}); res.Changed {
		t.Error("cancelling twice changes nothing")
	}
	if status, _ = RebootStatus.Call(ctx, c, Empty{}, CallOptions{}); status.Scheduled != nil {
		t.Errorf("still scheduled: %v", status.Scheduled)
	}

	// After the reboot the new kernel runs.
	m.Reboot()
	if status, _ = RebootStatus.Call(ctx, c, Empty{}, CallOptions{}); status.Required || status.Helps {
		t.Errorf("after rebooting: %+v", status)
	}
}

// A kernel that is there since before the server started, and doesn't run,
// won't after another restart either, as where the boot menu is set to an
// older one.
func TestRebootThatWouldNotHelp(t *testing.T) {
	now := time.Now()
	m := sim.New(sim.Options{Clock: func() time.Time { return now }})
	c, b := NewLocal(m.Backend(), nil), m.Backend()
	facts, err := b.Facts.Facts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	install := func(release string, at time.Time) {
		t.Helper()
		started := now
		now = at
		if err := b.Files.WriteFile(t.Context(), "/boot/vmlinuz-"+release+"+deb13-"+facts.Arch, []byte("a kernel"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		now = started
	}
	install("6.12.98", facts.BootTime.Add(-time.Hour))
	if got := must(t, RebootStatus, c, Empty{}); !got.Required || got.Helps {
		t.Errorf("a kernel that was there as the server started: %+v", got)
	}
	install("6.12.99", facts.BootTime.Add(time.Hour))
	if got := must(t, RebootStatus, c, Empty{}); !got.Required || !got.Helps {
		t.Errorf("a kernel that came since: %+v", got)
	}
}

func TestKernelDefaults(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	// did says what was done about the swap since the last time.
	did := func() (ops []string) {
		for _, call := range m.Calls() {
			if call.Area == "units" && call.Target == zramUnit && call.Op != "status" || strings.HasPrefix(call.Target, system.ZramPackage) && call.Op == "install" ||
				call.Target == system.ZramGeneratorFile && call.Op == "write" {
				ops = append(ops, call.Op)
			}
		}
		m.ResetCalls()
		return ops
	}
	in := KernelDefaultsInput{Zram: true, Overrides: map[string]string{"net.core.somaxconn": "8192"}}
	res, err := ApplyKernelDefaults.Call(ctx, c, in, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	// systemd may bring the swap up as soon as the package is there, which
	// has to be with its own settings and isn't to be broken off.
	if ops := did(); !slices.Equal(ops, []string{"write", "install", "start"}) {
		t.Errorf("the swap was turned on with %q", ops)
	}
	for k, want := range map[string]string{
		"net.ipv4.tcp_congestion_control": "bbr",
		"net.core.default_qdisc":          "fq",
		"net.core.somaxconn":              "8192",
	} {
		if got, err := b.Sysctl.Get(ctx, k); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", k, got, err, want)
		}
	}
	for _, p := range []string{system.KernelSysctlFile, system.ModulesLoadFile, system.ZramGeneratorFile} {
		if _, err := b.Files.Stat(ctx, p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if st, _ := b.Units.Status(ctx, zramUnit); !st.Active() {
		t.Errorf("zram swap isn't on: %+v", st)
	}
	if pkgs, _ := b.Packages.Installed(ctx, system.ZramPackage); len(pkgs) != 1 {
		t.Errorf("the zram generator isn't installed")
	}
	if res, err := ApplyKernelDefaults.Call(ctx, c, in, CallOptions{}); err != nil || res.Changed {
		t.Errorf("applying again = %+v, %v", res, err)
	}
	if ops := did(); len(ops) > 0 {
		t.Errorf("applying again did %q to the swap", ops)
	}

	// Swap that is on takes a new size when it is set up again.
	in.ZramConfig.SizePercent = 25
	if res, err := ApplyKernelDefaults.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("with another size = %+v, %v", res, err)
	}
	if ops := did(); !slices.Equal(ops, []string{"write", "stop", "start"}) {
		t.Errorf("the swap took its new size with %q", ops)
	}

	// Without its package it is off, whatever its settings say.
	if err := errors.Join(b.Units.Stop(ctx, zramUnit), b.Packages.Remove(ctx, false, system.ZramPackage)); err != nil {
		t.Fatal(err)
	}
	did()
	if res, err := ApplyKernelDefaults.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("without the package = %+v, %v", res, err)
	}
	if ops := did(); !slices.Equal(ops, []string{"install", "start"}) {
		t.Errorf("the swap came back with %q", ops)
	}

	// Turning zram off removes its configuration and stops it.
	res, err = ApplyKernelDefaults.Call(ctx, c, KernelDefaultsInput{}, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("without zram = %+v, %v", res, err)
	}
	if _, err := b.Files.Stat(ctx, system.ZramGeneratorFile); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the zram configuration should be gone: %v", err)
	}
	if st, _ := b.Units.Status(ctx, zramUnit); st.Active() {
		t.Error("zram swap should be off")
	}
	if got, _ := b.Sysctl.Get(ctx, "net.core.somaxconn"); got == "8192" {
		t.Error("the override should be gone with the input that set it")
	}

	for _, bad := range []map[string]string{{"kernel.modules_disabled": "1"}, {"net.core.somaxconn": "1\nkernel.x=1"}} {
		if _, err := ApplyKernelDefaults.Call(ctx, c, KernelDefaultsInput{Overrides: bad}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("override %v: %v", bad, err)
		}
	}
}

func TestTimeSync(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "clock"})
	c := NewLocal(m.Backend(), nil)
	b := m.Backend()
	// A server installed with another time zone is moved to UTC.
	if _, err := b.Exec.Run(ctx, system.Command{Path: progTimedatectl, Args: []string{"set-timezone", "Europe/Lisbon"}}); err != nil {
		t.Fatal(err)
	}
	in := TimeSyncInput{Sync: system.TimeSync{Servers: []string{"ntp.example.net"}}}
	res, err := ConfigureTimeSync.Call(ctx, c, in, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("configure = %+v, %v", res, err)
	}
	facts, _ := b.Facts.Facts(ctx)
	if facts.Timezone != "UTC" {
		t.Errorf("time zone = %s", facts.Timezone)
	}
	conf, err := b.Files.ReadFile(ctx, system.TimesyncdDropIn, 0)
	if err != nil || !strings.Contains(string(conf), "ntp.example.net") {
		t.Errorf("timesyncd configuration = %q, %v", conf, err)
	}
	if st, _ := b.Units.Status(ctx, timesyncdUnit); !st.Active() || st.UnitFileState != "enabled" {
		t.Errorf("timesyncd = %+v", st)
	}
	if res, err := ConfigureTimeSync.Call(ctx, c, in, CallOptions{}); err != nil || res.Changed {
		t.Errorf("configuring again = %+v, %v", res, err)
	}
}

func TestAutomaticUpdates(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	in := ConfigureUpdatesInput{Updates: system.UnattendedUpgrades{Enabled: true, Hold: []string{"mariadb-*"}}}
	res, err := ConfigureUpdates.Call(ctx, c, in, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("configure = %+v, %v", res, err)
	}
	if pkgs, _ := b.Packages.Installed(ctx, system.UnattendedPackage); len(pkgs) != 1 {
		t.Error("unattended-upgrades isn't installed")
	}
	conf, err := b.Files.ReadFile(ctx, system.UnattendedConfigFile, 0)
	if err != nil || !strings.Contains(string(conf), "mariadb-") {
		t.Errorf("configuration = %q, %v", conf, err)
	}
	if res, _ := ConfigureUpdates.Call(ctx, c, in, CallOptions{}); res.Changed {
		t.Error("the same settings change nothing")
	}
	targets := []string{}
	for _, e := range res.Effects {
		targets = append(targets, e.Target)
	}
	if !slices.Contains(targets, system.AutoUpgradesFile) {
		t.Errorf("effects = %v", targets)
	}
}
