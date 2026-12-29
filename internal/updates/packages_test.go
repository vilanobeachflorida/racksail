package updates

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// update changes the settings through the change pipeline.
func (s *server) update(t *testing.T, change func(spec *SettingsSpec)) {
	t.Helper()
	ctx := context.Background()
	set, err := s.updater.Settings(ctx)
	if err != nil || set == nil {
		t.Fatalf("settings: %v", err)
	}
	spec := set.Spec
	change(&spec)
	raw, _ := json.Marshal(spec)
	cs, err := s.engine.Submit(ctx, changeset.Request{Actor: s.admin, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Kind.Name(), ID: set.ID, Spec: raw, Revision: set.Revision}}})
	if err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.jobs.Wait(wctx, cs.Job); err != nil {
		t.Fatal(err)
	}
}

func TestSecurityUpdatesFromTheSettings(t *testing.T) {
	ctx := context.Background()
	s := newServer(t, newGitHub(t), "1.2.0", nil)
	set, _ := s.updater.Settings(ctx)
	if p := set.Spec.Packages; p == nil || !p.Security || p.Scheduled || p.Reboot {
		t.Fatalf("new settings take security updates only: %+v", p)
	}
	waitFor(t, "unattended-upgrades is set up", func() bool {
		data, err := s.machine.Backend().Files.ReadFile(ctx, system.AutoUpgradesFile, 1<<20)
		return err == nil && strings.Contains(string(data), `APT::Periodic::Unattended-Upgrade "1";`)
	})
	if installed, _ := s.machine.Backend().Packages.Installed(ctx, system.UnattendedPackage); len(installed) == 0 {
		t.Error("unattended-upgrades is installed")
	}
	conf := s.read(t, system.UnattendedConfigFile)
	if !strings.Contains(conf, "Debian-Security") || !strings.Contains(conf, `Automatic-Reboot "false"`) {
		t.Errorf("only security updates, without reboots: %s", conf)
	}

	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "02:30"}
	})
	conf = s.read(t, system.UnattendedConfigFile)
	if !strings.Contains(conf, `Automatic-Reboot "true"`) || !strings.Contains(conf, `Automatic-Reboot-Time "02:30"`) {
		t.Errorf("reboots at the reboot time: %s", conf)
	}
	s.update(t, func(spec *SettingsSpec) { spec.Packages = &PackageUpdates{} })
	if got := s.read(t, system.AutoUpgradesFile); !strings.Contains(got, `APT::Periodic::Unattended-Upgrade "0";`) {
		t.Errorf("security updates can be turned off: %s", got)
	}
	// Settings left empty take security updates.
	s.update(t, func(spec *SettingsSpec) { spec.Packages = nil })
	if got := s.read(t, system.AutoUpgradesFile); !strings.Contains(got, `APT::Periodic::Unattended-Upgrade "1";`) {
		t.Errorf("empty settings take security updates: %s", got)
	}
}

// Each kind of update labels its snapshots as the agent takes them, and says
// how long they are kept.
func TestSnapshotLabels(t *testing.T) {
	for _, c := range []struct{ start, version, want string }{
		{labelUpdate, "0.2.0-beta.3", "update_0_2_0_beta_3"},
		{labelPackages, "20261001_0400", "packages_20261001_0400"},
		{labelOSUpgrade, "forky", "os_upgrade_forky"},
		{LabelServer, "1.4.0-rc.1", "cluster_upgrade_1_4_0_rc_1"},
		{LabelServer, strings.Repeat("9", 80), "cluster_upgrade_" + strings.Repeat("9", 48)},
	} {
		got := SnapshotLabel(c.start, c.version)
		if got != c.want || (agent.SnapshotPathsInput{Paths: []string{"/"}, Label: got}).Validate() != nil {
			t.Errorf("the label of %s %s is %s, not %s", c.start, c.version, got, c.want)
		}
		if Snapshots[c.start+"_"] < 7*24*time.Hour {
			t.Errorf("the snapshots of %s are kept for %s", got, Snapshots[c.start+"_"])
		}
	}
}

func TestUpgradePackages(t *testing.T) {
	ctx := context.Background()
	s := newServer(t, newGitHub(t), "1.2.0", nil)
	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "04:00"}
	})
	if err := s.machine.Backend().Packages.Install(ctx, system.PackageRequest{Name: "openssh-server"}); err != nil {
		t.Fatal(err)
	}
	s.machine.OfferUpgrade("openssh-server", "1:10.0p1-8")

	// The preview says what will happen, without doing it.
	set, _ := s.updater.Settings(ctx)
	cs, err := s.engine.Submit(ctx, changeset.Request{Actor: s.admin, DryRun: true, Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Kind.Name(), ID: set.ID, Action: "upgrade_packages"}}})
	if err != nil {
		t.Fatal(err)
	}
	var snapshots, upgrades int
	for _, e := range cs.Effects {
		switch {
		case e.Type == system.EffectStorage && e.Action == "snapshot":
			snapshots++
		case e.Type == system.EffectPackage && e.Action == "upgrade":
			upgrades++
		}
	}
	if snapshots == 0 || upgrades != 1 {
		t.Errorf("the preview shows snapshots and the upgrade: %s", mustJSON(cs.Effects))
	}

	// An update asks for a reboot, which is scheduled for the reboot time.
	files := s.machine.Backend().Files
	if err := mkdirAll(ctx, files, "/run"); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, "/run/reboot-required", nil, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	cs, err = s.action(t, "upgrade_packages", nil)
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("upgrade: %v %s", err, mustJSON(cs))
	}
	set, _ = s.updater.Settings(ctx)
	got := set.Status.Packages
	if got == nil || got.Upgraded != 1 || got.Error != "" || len(got.Snapshots) == 0 {
		t.Fatalf("the status says what was upgraded: %+v", got)
	}
	if v, _ := s.machine.Backend().Packages.Installed(ctx, "openssh-server"); len(v) == 0 || v[0].Version != "1:10.0p1-8" {
		t.Errorf("the package was upgraded: %+v", v)
	}
	os := set.Status.OS
	if os == nil || !os.RebootRequired || os.RebootAt == nil || os.RebootAt.Hour() != 4 || os.RebootAt.Minute() != 0 {
		t.Fatalf("a reboot is scheduled for 04:00: %+v", os)
	}
	if _, err := s.machine.Backend().Units.ReadUnit(ctx, "racksail-reboot.timer"); err != nil {
		t.Errorf("the reboot timer is in place: %v", err)
	}
	types := s.eventTypes()
	for _, want := range []string{EventPackagesUpgraded.Name, EventRebootScheduled.Name} {
		if !slices.Contains(types, want) {
			t.Errorf("%s is published: %v", want, types)
		}
	}

	// Nothing else starts while Racksail restarts onto a new release.
	s.updater.mu.Lock()
	s.updater.installed = time.Now()
	s.updater.mu.Unlock()
	if _, err := s.updater.UpgradePackages(ctx); err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Errorf("an upgrade waits for the restart: %v", err)
	}
}

func TestScheduledPackageUpgrades(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Date(2026, 10, 16, 1, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	set := func(t time.Time) {
		mu.Lock()
		now = t
		mu.Unlock()
	}
	s := newServer(t, newGitHub(t), "1.2.0", func(o *Options) { o.Now = clock })
	if err := s.machine.Backend().Packages.Install(ctx, system.PackageRequest{Name: "openssh-server"}); err != nil {
		t.Fatal(err)
	}
	s.machine.OfferUpgrade("openssh-server", "1:10.0p1-8")
	ran := func() *PackagesStatus {
		st, _ := s.updater.Settings(ctx)
		return st.Status.Packages
	}

	// Off by default.
	s.updater.scheduled(ctx)
	time.Sleep(50 * time.Millisecond)
	if ran() != nil {
		t.Fatal("scheduled upgrades are off unless asked for")
	}
	s.update(t, func(spec *SettingsSpec) {
		spec.Window = &Window{Start: "03:00", End: "05:00"}
		spec.Packages = &PackageUpdates{Security: true, Scheduled: true}
	})
	// Outside the window nothing happens.
	s.updater.scheduled(ctx)
	time.Sleep(50 * time.Millisecond)
	if ran() != nil {
		t.Fatal("scheduled upgrades wait for the window")
	}
	set(time.Date(2026, 10, 16, 3, 10, 0, 0, time.UTC))
	s.updater.scheduled(ctx)
	waitFor(t, "the scheduled upgrade ran", func() bool { p := ran(); return p != nil && p.Upgraded == 1 })
	first := ran().At

	// Once a day: an hour later in the same window, nothing runs again.
	set(time.Date(2026, 10, 16, 4, 10, 0, 0, time.UTC))
	s.updater.scheduled(ctx)
	time.Sleep(50 * time.Millisecond)
	if !ran().At.Equal(first) {
		t.Error("packages are upgraded once a day")
	}
	set(time.Date(2026, 10, 17, 3, 5, 0, 0, time.UTC))
	s.updater.scheduled(ctx)
	waitFor(t, "the next day's upgrade ran", func() bool { return ran().At.After(first) })
}

// A night with both a release and packages to install does both: the
// packages go first, since the release restarts the panel, which turns away
// what comes after it.
func TestPackagesAndAReleaseTheSameNight(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 16, 3, 10, 0, 0, time.UTC)
	s := newServer(t, newGitHub(t, release{"v1.3.0", []byte("racksail 1.3.0")}), "1.2.0", func(o *Options) { o.Now = func() time.Time { return now } })
	if err := s.machine.Backend().Packages.Install(ctx, system.PackageRequest{Name: "openssh-server"}); err != nil {
		t.Fatal(err)
	}
	s.machine.OfferUpgrade("openssh-server", "1:10.0p1-8")
	s.update(t, func(spec *SettingsSpec) {
		spec.Automatic = true
		spec.Window = &Window{Start: "03:00", End: "05:00"}
		spec.Packages = &PackageUpdates{Security: true, Scheduled: true}
	})
	if _, err := s.updater.Check(ctx); err != nil {
		t.Fatal(err)
	}
	s.updater.nightly(ctx)
	waitFor(t, "the release is installed", func() bool { return s.read(t, binaryPath) == "racksail 1.3.0" })
	waitFor(t, "the change sets are done", func() bool {
		list, _, err := s.jobs.List(ctx, jobs.Filter{})
		return err == nil && !slices.ContainsFunc(list, func(j *jobs.Job) bool { return !j.State.Done() })
	})
	list, _, err := s.jobs.List(ctx, jobs.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range list {
		if j.State != jobs.StateSucceeded {
			t.Errorf("%s: %s, %v", j.Title, j.State, j.Error)
		}
	}
	if st, err := s.updater.Settings(ctx); err != nil || st.Status.Packages == nil || st.Status.Packages.Upgraded != 1 {
		t.Errorf("the packages weren't upgraded: %+v, %v", st.Status.Packages, err)
	}
}

func TestNextAt(t *testing.T) {
	now := time.Date(2026, 10, 16, 3, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		hhmm string
		want time.Time
	}{
		{"04:00", time.Date(2026, 10, 16, 4, 0, 0, 0, time.UTC)},
		{"02:00", time.Date(2026, 10, 17, 2, 0, 0, 0, time.UTC)},
		// A time too close to now waits for the next day.
		{"03:00", time.Date(2026, 10, 17, 3, 0, 0, 0, time.UTC)},
		{"nonsense", time.Date(2026, 10, 16, 4, 0, 0, 0, time.UTC)},
	} {
		if got := nextAt(now, c.hhmm); !got.Equal(c.want) {
			t.Errorf("nextAt(%s) = %s, want %s", c.hhmm, got, c.want)
		}
	}
}

// A reboot an upgrade scheduled follows the settings as they change: a new
// reboot time moves it, and turning reboots off or deleting the settings
// cancels it. An upgrade does the same for a reboot the settings' change
// couldn't reach, such as while the agent was away.
func TestScheduledRebootFollowsTheSettings(t *testing.T) {
	ctx := context.Background()
	s := newServer(t, newGitHub(t), "1.2.0", nil)
	files := s.machine.Backend().Files
	if err := mkdirAll(ctx, files, "/run"); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, "/run/reboot-required", nil, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	scheduled := func() *time.Time {
		t.Helper()
		info, err := agent.RebootStatus.Call(ctx, s.agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return info.Scheduled
	}
	shown := func() *time.Time {
		set, _ := s.updater.Settings(ctx)
		if set == nil || set.Status.OS == nil {
			return nil
		}
		return set.Status.OS.RebootAt
	}
	at := func(when *time.Time, hhmm string) bool { return when != nil && atClock(*when, hhmm) }
	upgrade := func() {
		t.Helper()
		if cs, err := s.action(t, "upgrade_packages", nil); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("upgrade: %v %s", err, mustJSON(cs))
		}
	}
	elsewhere := func(hhmm string) {
		t.Helper()
		if _, err := agent.ScheduleReboot.Call(ctx, s.agent, agent.ScheduleRebootInput{At: nextAt(time.Now(), hhmm)}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "04:00"}
	})
	upgrade()
	if when := scheduled(); !at(when, "04:00") {
		t.Fatalf("the upgrade schedules a reboot at 04:00: %v", when)
	}

	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "02:30"}
	})
	if when := scheduled(); !at(when, "02:30") || !at(shown(), "02:30") {
		t.Errorf("a new reboot time moves the reboot: %v, shown as %v", when, shown())
	}

	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, RebootTime: "02:30"}
	})
	if when := scheduled(); when != nil || shown() != nil {
		t.Errorf("turning reboots off cancels the reboot: %v, shown as %v", when, shown())
	}
	if _, err := s.machine.Backend().Units.ReadUnit(ctx, "racksail-reboot.timer"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the reboot timer is removed: %v", err)
	}
	upgrade()
	if when := scheduled(); when != nil {
		t.Errorf("an upgrade schedules no reboot while reboots are off: %v", when)
	}
	elsewhere("04:00")
	upgrade()
	if when := scheduled(); when != nil || shown() != nil {
		t.Errorf("an upgrade cancels a reboot the settings don't allow: %v, shown as %v", when, shown())
	}

	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "02:30"}
	})
	elsewhere("04:00")
	upgrade()
	if when := scheduled(); !at(when, "02:30") || !at(shown(), "02:30") {
		t.Errorf("an upgrade moves a reboot to the reboot time: %v, shown as %v", when, shown())
	}

	set, _ := s.updater.Settings(ctx)
	cs, err := s.engine.Submit(ctx, changeset.Request{Actor: s.admin, Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Kind.Name(), ID: set.ID, Revision: set.Revision}}})
	if err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.jobs.Wait(wctx, cs.Job); err != nil {
		t.Fatal(err)
	}
	if when := scheduled(); when != nil {
		t.Errorf("deleting the settings cancels the reboot: %v", when)
	}
}
