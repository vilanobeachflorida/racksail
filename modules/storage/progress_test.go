package storage

import (
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// How far a parity pool's run is shows where the run does, and only while it
// goes on.
func TestObservePoolProgress(t *testing.T) {
	spec := PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001", Slot: "disk1"}, {Serial: "P0001", Role: RoleParity, Slot: "parity1"}}}
	idle := agent.ParityReport{Sync: "idle", Scrub: "idle", Repair: "idle"}
	look := func(change func(*agent.ParityReport), far system.SnapraidProgress, units ...system.UnitState) PoolStatus {
		r, st := idle, PoolStatus{}
		r.Progress = &far
		change(&r)
		observePool(&st, spec, agent.PoolState{Mounted: true, Parity: &r, Units: units}, nil, time.Now(), defaultSettingsSpec)
		return st
	}
	st := look(func(r *agent.ParityReport) { r.Sync, r.Building = "running", true }, system.SnapraidProgress{Run: "sync", Percent: 12, MinutesLeft: 1471})
	if p := st.Parity.Progress; p == nil || p.Percent != 12 || p.MinutesLeft != 1471 || st.Scrub.Percent != 0 || st.Rebuild != nil {
		t.Errorf("while the parity is built: %+v, parity %+v", st, st.Parity)
	}
	st = look(func(r *agent.ParityReport) { r.Scrub = "running" }, system.SnapraidProgress{Run: "scrub", Percent: 40, MinutesLeft: 90})
	if !st.Scrub.Running || st.Scrub.Percent != 40 {
		t.Errorf("while a scrub runs: %+v", st.Scrub)
	}
	// A scrub that found damage checks which files hold it, which is no
	// part of the scrub's own way.
	st = look(func(r *agent.ParityReport) { r.Scrub = "running" }, system.SnapraidProgress{Run: "check", Percent: 40})
	if !st.Scrub.Running || st.Scrub.Percent != 0 {
		t.Errorf("while a scrub checks what it found: %+v", st.Scrub)
	}
	fix := system.UnitState{Name: system.PoolTaskUnit("media", "fix", "disk1"), ActiveState: "activating"}
	held := func(r *agent.ParityReport) { r.Rebuilding = []string{"disk1"} }
	far := system.SnapraidProgress{Run: "fix", Percent: 63, MinutesLeft: 300}
	if st = look(held, far, fix); st.Rebuild == nil || st.Rebuild.Action != "fix" || st.Rebuild.Percent != 63 || st.Parity.Progress == nil {
		t.Errorf("while a disk is rebuilt: %+v, parity %+v", st.Rebuild, st.Parity)
	}
	fix.ActiveState = "inactive"
	if st = look(held, far, fix); st.Rebuild == nil || st.Rebuild.Percent != 0 || st.Parity.Progress != nil {
		t.Errorf("while a rebuild waits: %+v, parity %+v", st.Rebuild, st.Parity)
	}
	if st = look(func(*agent.ParityReport) {}, far); st.Parity.Progress != nil {
		t.Errorf("with nothing running: %+v", st.Parity)
	}
}

// A parity pool's scrubs are SnapRAID's, whose service tells when the last
// one came to its end. systemd forgets that when the server restarts.
func TestObservePoolParityScrubFinished(t *testing.T) {
	spec := PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001", Slot: "disk1"}, {Serial: "P0001", Role: RoleParity, Slot: "parity1"}}}
	var st PoolStatus
	look := func(state string, errors int64, unit system.UnitState) time.Time {
		unit.Name = system.SnapraidUnitName("media", "scrub", "service")
		r := agent.ParityReport{Sync: "idle", Scrub: state, Repair: "idle", Synced: true, Built: true, Errors: errors}
		observePool(&st, spec, agent.PoolState{Mounted: true, Parity: &r, Units: []system.UnitState{unit}}, nil, time.Now(), defaultSettingsSpec)
		return st.Scrub.Finished
	}
	first := time.Date(2026, 12, 1, 4, 10, 0, 0, time.UTC)
	second, third := first.AddDate(0, 0, 7), first.AddDate(0, 0, 14)
	for _, c := range []struct {
		name   string
		state  string
		errors int64
		unit   system.UnitState
		want   time.Time
	}{
		{"before the first", "idle", 0, system.UnitState{}, time.Time{}},
		{"after the first", "idle", 0, system.UnitState{FinishedAt: first}, first},
		{"while one runs", "running", 0, system.UnitState{ActiveState: "activating", FinishedAt: first}, first},
		{"after one that was stopped", "failed", 0, system.UnitState{FinishedAt: second, ExitStatus: system.SnapraidStopped}, first},
		{"after one that found damage", "failed", 3, system.UnitState{FinishedAt: second, ExitStatus: 1}, second},
		{"after one that failed", "failed", 0, system.UnitState{FinishedAt: third, ExitStatus: 1}, second},
		{"after the server restarted", "idle", 0, system.UnitState{}, second},
	} {
		if got := look(c.state, c.errors, c.unit); !got.Equal(c.want) {
			t.Errorf("%s: finished %s, want %s", c.name, got, c.want)
		}
	}
}

// The less a run still takes, the sooner its pool is looked at again; with
// nothing running, the resync does.
func TestLookAgain(t *testing.T) {
	left := func(minutes int) PoolStatus {
		return PoolStatus{Parity: &agent.ParityReport{Progress: &system.SnapraidProgress{Run: "sync", Percent: 5, MinutesLeft: minutes}}}
	}
	for name, c := range map[string]struct {
		st     PoolStatus
		parity bool
		want   time.Duration
	}{
		"nothing runs":                      {PoolStatus{}, false, 0},
		"nothing runs on a parity pool":     {PoolStatus{Parity: &agent.ParityReport{}}, false, 0},
		"a rebuild waits":                   {PoolStatus{Parity: &agent.ParityReport{}, Rebuild: &RebuildState{Action: "fix"}}, false, 0},
		"a sync that says nothing yet":      {PoolStatus{Parity: &agent.ParityReport{}}, true, time.Minute},
		"a sync with a day left":            {left(24 * 60), true, 10 * time.Minute},
		"a sync with four hours left":       {left(4 * 60), true, 4*time.Minute + 48*time.Second},
		"a sync that is nearly through":     {left(3), true, time.Minute},
		"an array that takes in a disk":     {PoolStatus{Rebuild: &RebuildState{Action: "recover"}}, false, 5 * time.Minute},
		"a scrub of another pool's own":     {PoolStatus{Scrub: ScrubState{Running: true}}, false, 5 * time.Minute},
		"a scrub that ended on such a pool": {PoolStatus{Scrub: ScrubState{Finished: time.Now()}}, false, 0},
	} {
		if got := lookAgain(c.st, c.parity); got != c.want {
			t.Errorf("%s: in %s, want %s", name, got, c.want)
		}
	}
}

// A job that follows a run goes as far as the run says, within its part of
// the job.
func TestRunPercent(t *testing.T) {
	if got := runPercent(nil, "fix", 10, 70); got != 10 {
		t.Errorf("with no parity read: %v", got)
	}
	p := &agent.ParityReport{Progress: &system.SnapraidProgress{Run: "fix", Percent: 50, MinutesLeft: 300}}
	if got, left := runPercent(p, "fix", 10, 70), runLeft(p, "fix"); got != 40 || left != ": about 5 hours left" {
		t.Errorf("half way: %v%q", got, left)
	}
	if got, left := runPercent(p, "sync", 70, 100), runLeft(p, "sync"); got != 70 || left != "" {
		t.Errorf("by another run: %v%q", got, left)
	}
}
