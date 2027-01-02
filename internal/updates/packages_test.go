package updates

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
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

	// Racksail restarts the server itself for them, once nothing is under
	// way that a restart would break into.
	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "02:30"}
	})
	if conf = s.read(t, system.UnattendedConfigFile); !strings.Contains(conf, `Automatic-Reboot "false"`) {
		t.Errorf("unattended-upgrades reboots the server: %s", conf)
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
	upgraded, _, err := s.log.QueryEvents(ctx, events.Query{Limit: 100, Types: []string{EventPackagesUpgraded.Name}})
	if err != nil || len(upgraded) != 1 || upgraded[0].Message != "One of the server's packages was upgraded." {
		t.Errorf("what was upgraded = %+v, %v", upgraded, err)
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

// A security update that installed itself gets the reboot it needs, when the
// settings allow one, and only while a reboot would help.
func TestRebootForSecurityUpdates(t *testing.T) {
	ctx := context.Background()
	s := newServer(t, newGitHub(t), "1.2.0", nil)
	files := s.machine.Backend().Files
	write := func(p string) {
		t.Helper()
		if err := files.WriteFile(ctx, p, nil, 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	look := func() *OSStatus {
		t.Helper()
		if err := s.updater.RefreshOS(ctx); err != nil {
			t.Fatal(err)
		}
		set, _ := s.updater.Settings(ctx)
		return set.Status.OS
	}
	if err := mkdirAll(ctx, files, "/run"); err != nil {
		t.Fatal(err)
	}
	write("/run/reboot-required")
	if os := look(); !os.RebootRequired || os.RebootAt != nil {
		t.Errorf("a reboot nobody allowed: %+v", os)
	}
	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "04:00"}
	})
	// What is being installed sees to it itself.
	s.updater.mu.Lock()
	if os := look(); os.RebootAt != nil {
		t.Errorf("a reboot scheduled during an upgrade: %+v", os)
	}
	s.updater.mu.Unlock()
	for range 2 {
		if os := look(); os.RebootAt == nil || !atClock(*os.RebootAt, "04:00") {
			t.Errorf("the reboot a security update needs: %+v", os)
		}
	}
	if n := len(slices.DeleteFunc(s.eventTypes(), func(e string) bool { return e != EventRebootScheduled.Name })); n != 1 {
		t.Errorf("the reboot was announced %d times", n)
	}

	// After it the server starts an older kernel all the same, as its boot
	// menu says, and isn't restarted for that night after night.
	if _, err := agent.CancelReboot.Call(ctx, s.agent, agent.Empty{}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Remove(ctx, "/run/reboot-required"); err != nil {
		t.Fatal(err)
	}
	s.machine.InstalledBefore("/boot/vmlinuz-6.12.99+deb13-amd64")
	if os := look(); !os.RebootRequired || os.RebootAt != nil {
		t.Errorf("a reboot that wouldn't help: %+v", os)
	}
}

// A night with both a release and packages to install does both: the
// packages go first, since the release restarts the panel, which turns away
// what comes after it, and they do so even when the release's job is the
// first to run. They may take so long that the updater looks again
// meanwhile, and the release is asked for once all the same.
func TestPackagesAndAReleaseTheSameNight(t *testing.T) {
	ctx := context.Background()
	var late atomic.Int64
	now := func() time.Time {
		return time.Date(2026, 10, 16, 3, 10, 0, 0, time.UTC).Add(time.Duration(late.Load()))
	}
	var s *server
	runs := func() bool {
		list, _, err := s.jobs.List(ctx, jobs.Filter{State: jobs.StateRunning})
		return err == nil && slices.ContainsFunc(list, func(j *jobs.Job) bool { return j.Title == "Update Racksail to 1.3.0" })
	}
	s = newServer(t, newGitHub(t, release{"v1.3.0", []byte("racksail 1.3.0")}), "1.2.0", func(o *Options) {
		o.Now = now
		submit := o.Submit
		var packages changeset.Request
		o.Submit = func(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
			switch req.Changes[0].Action {
			case "upgrade_packages":
				packages = req
				return nil, nil
			case "install":
				if _, err := submit(ctx, req); err != nil {
					return nil, err
				}
				waitFor(t, "the release's job runs", runs)
				req = packages
			}
			return submit(ctx, req)
		}
	})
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
	s.updater.mu.Lock()
	s.updater.nightly(ctx)
	late.Store(int64(time.Hour))
	s.updater.nightly(ctx)
	s.updater.mu.Unlock()
	waitFor(t, "the release is installed", func() bool { return s.read(t, binaryPath) == "racksail 1.3.0" })
	waitFor(t, "the change sets are done", func() bool {
		list, _, err := s.jobs.List(ctx, jobs.Filter{})
		return err == nil && !slices.ContainsFunc(list, func(j *jobs.Job) bool { return !j.State.Done() })
	})
	list, _, err := s.jobs.List(ctx, jobs.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var asked int
	for _, j := range list {
		if j.State != jobs.StateSucceeded {
			t.Errorf("%s: %s, %v", j.Title, j.State, j.Error)
		}
		if j.Title == "Update Racksail to 1.3.0" {
			asked++
		}
	}
	if asked != 1 {
		t.Errorf("the release was asked for %d times", asked)
	}
	if st, err := s.updater.Settings(ctx); err != nil || st.Status.Packages == nil || st.Status.Packages.Upgraded != 1 {
		t.Errorf("the packages weren't upgraded: %+v, %v", st.Status.Packages, err)
	}
}

// A release that couldn't be installed is tried again the next time the
// updater looks.
func TestAReleaseThatFailedIsTriedAgain(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 16, 3, 10, 0, 0, time.UTC)
	broken := errors.New("the disk is full")
	s := newServer(t, newGitHub(t, release{"v1.3.0", []byte("racksail 1.3.0")}), "1.2.0", func(o *Options) {
		o.Now = func() time.Time { return now }
		backup := o.Backup
		o.Backup = func(ctx context.Context, dest string) error {
			if broken != nil {
				return broken
			}
			return backup(ctx, dest)
		}
	})
	s.update(t, func(spec *SettingsSpec) {
		spec.Automatic = true
		spec.Window = &Window{Start: "03:00", End: "05:00"}
	})
	if _, err := s.updater.Check(ctx); err != nil {
		t.Fatal(err)
	}
	idle := func() {
		t.Helper()
		waitFor(t, "the change sets are done", func() bool {
			done, err := s.jobs.Idle(ctx)
			return err == nil && done
		})
	}
	s.updater.nightly(ctx)
	idle()
	if got := s.read(t, binaryPath); got != "racksail 1.2.0" {
		t.Fatalf("the server runs %s", got)
	}
	broken = nil
	s.updater.nightly(ctx)
	idle()
	if got := s.read(t, binaryPath); got != "racksail 1.3.0" {
		t.Errorf("the server runs %s", got)
	}
}

// An upgrade that ends after the reboot time leaves the reboot to the next
// day, rather than asking for one that has passed.
func TestAnUpgradePastTheRebootTime(t *testing.T) {
	ctx := context.Background()
	began := nextAt(time.Now().UTC(), "03:50")
	var looks atomic.Int64
	s := newServer(t, newGitHub(t), "1.2.0", func(o *Options) {
		// The upgrade takes twenty minutes: the clock moves on once it began.
		o.Now = func() time.Time {
			if looks.Add(1) == 1 {
				return began
			}
			return began.Add(20 * time.Minute)
		}
	})
	s.update(t, func(spec *SettingsSpec) {
		spec.Packages = &PackageUpdates{Security: true, Reboot: true, RebootTime: "04:00"}
	})
	files := s.machine.Backend().Files
	if err := mkdirAll(ctx, files, "/run"); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, "/run/reboot-required", nil, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	looks.Store(0)
	if _, err := s.updater.UpgradePackages(ctx); err != nil {
		t.Fatal(err)
	}
	info, err := agent.RebootStatus.Call(ctx, s.agent, agent.Empty{}, agent.CallOptions{})
	if want := began.Add(24*time.Hour + 10*time.Minute); err != nil || info.Scheduled == nil || !info.Scheduled.Equal(want) {
		t.Errorf("the reboot is at %v, not %s (%v)", info.Scheduled, want, err)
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
