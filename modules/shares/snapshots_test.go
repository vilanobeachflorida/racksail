package shares

import (
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

func TestSnapshotNames(t *testing.T) {
	at := time.Date(2026, 10, 20, 1, 30, 5, 0, time.FixedZone("EDT", -4*3600))
	name := snapshotName(at)
	if name != "@GMT-2026.10.20-05.30.05" {
		t.Fatalf("name = %s", name)
	}
	back, ok := snapshotTime(name)
	if !ok || !back.Equal(at) {
		t.Fatalf("read back %v, %v", back, ok)
	}
	if _, ok := snapshotTime("before-upgrade"); ok {
		t.Fatal("a name the module didn't give was read as a snapshot")
	}
}

func TestSnapshotDue(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	hourAgo := snapshotName(now.Add(-time.Hour))
	tests := []struct {
		name  string
		s     Snapshots
		names []string
		want  bool
	}{
		{"off", Snapshots{}, nil, false},
		{"none yet", Snapshots{Enabled: true}, nil, true},
		{"daily, an hour ago", Snapshots{Enabled: true}, []string{hourAgo}, false},
		{"hourly, an hour ago", Snapshots{Enabled: true, Schedule: ScheduleHourly}, []string{hourAgo}, true},
		{"hourly, a timer a little early", Snapshots{Enabled: true, Schedule: ScheduleHourly}, []string{snapshotName(now.Add(-59 * time.Minute))}, true},
		{"weekly, two days ago", Snapshots{Enabled: true, Schedule: ScheduleWeekly}, []string{snapshotName(now.Add(-48 * time.Hour))}, false},
		{"others' names ignored", Snapshots{Enabled: true}, []string{"manual"}, true},
	}
	for _, tt := range tests {
		if got := snapshotDue(tt.s, tt.names, now); got != tt.want {
			t.Errorf("%s: due = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestSnapshotsToPrune(t *testing.T) {
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var names []string
	for i := range 5 {
		names = append(names, snapshotName(start.Add(time.Duration(i)*24*time.Hour)))
	}
	names = append(names, "manual")
	slices.Reverse(names)
	got := snapshotsToPrune(Snapshots{Enabled: true, Keep: 3}, names)
	want := []string{snapshotName(start), snapshotName(start.Add(24 * time.Hour))}
	if !slices.Equal(got, want) {
		t.Errorf("pruned %v, want %v", got, want)
	}
	if got := snapshotsToPrune(Snapshots{Enabled: true}, names); got != nil {
		t.Errorf("the default keeps 14, but %v were pruned", got)
	}
	if got := snapshotsToPrune(Snapshots{}, names); len(got) != 5 {
		t.Errorf("turning snapshots off prunes the module's, got %v", got)
	}
}

func TestSnapshotSteps(t *testing.T) {
	data := tankShares + "share_media/data"
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	var existing []string
	for i := range 3 {
		existing = append(existing, snapshotName(now.Add(-time.Duration(3-i)*24*time.Hour)))
	}
	steps := snapshotSteps(data, Snapshots{Enabled: true, Keep: 3}, existing, now)
	var ops []string
	for _, s := range steps {
		ops = append(ops, s.Op)
	}
	want := []string{agent.EnsureDir.Name(), agent.CreateSnapshot.Name(), agent.DeleteSubvolume.Name()}
	if !slices.Equal(ops, want) {
		t.Fatalf("steps = %v, want %v", ops, want)
	}
	if in := steps[1].Input.(agent.SnapshotInput); in.Dest != tankShares+"share_media/snapshots/@GMT-2026.10.20-12.00.00" || !in.ReadOnly {
		t.Errorf("snapshot = %+v", in)
	}
	if in := steps[2].Input.(agent.SubvolumeInput); in.Path != tankShares+"share_media/snapshots/"+existing[0] {
		t.Errorf("pruned %s, want the oldest", in.Path)
	}
	if steps := snapshotSteps(data, Snapshots{Enabled: true, Keep: 3}, existing[1:], now.Add(-time.Hour)); len(steps) != 0 {
		t.Errorf("nothing was due, but the steps were %v", steps)
	}
}
