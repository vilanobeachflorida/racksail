package shares

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func TestSnapshotNames(t *testing.T) {
	at := time.Date(2026, 10, 20, 1, 30, 5, 0, time.FixedZone("EDT", -4*3600))
	name := snapshotName(at)
	if name != "GMT-2026.10.20-05.30.05" {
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
	got := snapshotsToPrune(3, names)
	want := []string{snapshotName(start), snapshotName(start.Add(24 * time.Hour))}
	if !slices.Equal(got, want) {
		t.Errorf("pruned %v, want %v", got, want)
	}
	if got := snapshotsToPrune((Snapshots{Enabled: true}).keep(), names); got != nil {
		t.Errorf("the default keeps 14, but %v were pruned", got)
	}
}

// A share's snapshots are taken read-only beside it, named for previous
// versions by the server's clock, pruned past how many it keeps, and
// removed with it.
func TestTakeAndRemoveSnapshots(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	m := sim.New(sim.Options{Hostname: "nas", Clock: func() time.Time { return now }})
	c := agent.NewLocal(m.Backend(), nil)
	dir := tankShares + "share_media/data"
	makeShareDir(t, m, c, dir)
	if err := m.Backend().Files.WriteFile(ctx, dir+"/report.txt", []byte("draft"), 0o660, shareFiles); err != nil {
		t.Fatal(err)
	}
	in := SnapshotInput{Source: dir, Keep: 2}
	var taken []string
	for i := range 3 {
		now = now.Add(time.Duration(i+1) * time.Hour)
		check, err := TakeSnapshot.Call(ctx, c, in, agent.CallOptions{Check: true})
		if err != nil || !check.Changed {
			t.Fatalf("check %d = %+v, %v", i, check, err)
		}
		res, err := TakeSnapshot.Call(ctx, c, in, agent.CallOptions{})
		if err != nil || res.Name != snapshotName(now) {
			t.Fatalf("snapshot %d = %+v, %v", i, res, err)
		}
		taken = append(taken, res.Name)
		if i == 2 && !slices.Equal(res.Pruned, taken[:1]) {
			t.Errorf("the third snapshot pruned %v, want the oldest", res.Pruned)
		}
	}
	info, err := InspectShare.Call(ctx, c, InspectInput{Path: dir}, agent.CallOptions{})
	if err != nil || !info.Exists || !slices.Equal(info.Snapshots, taken[1:]) || info.Hostname != "nas" {
		t.Fatalf("the share = %+v, %v; want %v", info, err, taken[1:])
	}
	snap := path.Join(snapshotDir(dir), taken[2], "report.txt")
	if got, err := m.Backend().Files.ReadFile(ctx, snap, 0); err != nil || string(got) != "draft" {
		t.Errorf("the snapshot holds %q, %v", got, err)
	}
	// The same second takes no second snapshot.
	if again, err := TakeSnapshot.Call(ctx, c, in, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("again in the same second = %+v, %v", again, err)
	}
	for i, want := range []bool{true, false} {
		res, err := RemoveSnapshots.Call(ctx, c, SharePathInput{Path: dir}, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("removing %d = %+v, %v", i, res, err)
		}
	}
	if _, err := m.Backend().Files.Stat(ctx, snapshotDir(dir)); err == nil {
		t.Error("the snapshots' directory is still there")
	}
	if (SnapshotInput{Source: "/etc", Keep: 1}).Validate() == nil || (SnapshotInput{Source: dir}).Validate() == nil {
		t.Error("a snapshot outside the data disks, or keeping none, was accepted")
	}
}

// Turning a share's snapshots off keeps those it took, which Windows no
// longer lists, until someone removes them, those named or every one, to
// free the space they take.
func TestDeleteSnapshots(t *testing.T) {
	var mu sync.Mutex
	now := time.Now().UTC().Truncate(time.Second)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	te := newEnvWith(t, modulestest.Options{Machine: sim.New(sim.Options{Hostname: "nas", Clock: clock})}, nil)
	ctx := context.Background()
	docs := store.NewID("share")
	spec := ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}, Guest: GuestRead, Snapshots: Snapshots{Enabled: true, Keep: 5}}
	te.apply(t, "Docs", create(t, Share.Name(), docs, store.ServerScope(), spec, nil))
	te.makeVolumes(t, docs)
	var names []string
	for range 3 {
		cs := te.apply(t, "Snapshot Docs", action(Share.Name(), docs, actionSnapshot, nil))
		var out SnapshotOutput
		if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil {
			t.Fatal(err)
		}
		names = append(names, out.Name)
		mu.Lock()
		now = now.Add(time.Hour)
		mu.Unlock()
	}
	dir := te.share(t, docs).Status.Path
	there := func() []string {
		t.Helper()
		var out []string
		entries, _ := te.Machine.Backend().Files.ReadDir(ctx, snapshotDir(dir))
		for _, e := range entries {
			out = append(out, path.Base(e.Path))
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(there(), names) {
		t.Fatalf("the snapshots = %v, want %v", there(), names)
	}

	spec.Snapshots.Enabled = false
	te.apply(t, "No more snapshots", change(t, Share.Name(), docs, spec, nil))
	if s := te.share(t, docs); len(s.Status.Snapshots) != 3 || !slices.Equal(there(), names) {
		t.Fatalf("turning snapshots off removed some: %+v", s.Status.Snapshots)
	}
	if strings.Contains(te.read(t, sambaConfFile), "shadow_copy2") {
		t.Error("Windows still lists the snapshots of a share that takes none")
	}
	te.apply(t, "Remove the oldest", action(Share.Name(), docs, actionDeleteSnapshots, DeleteSnapshotsInput{Names: names[:1]}))
	if s := te.share(t, docs); len(s.Status.Snapshots) != 2 || !slices.Equal(there(), names[1:]) {
		t.Errorf("after removing the oldest: %v, %+v", there(), s.Status.Snapshots)
	}
	te.apply(t, "Remove the rest", action(Share.Name(), docs, actionDeleteSnapshots, nil))
	if s := te.share(t, docs); len(s.Status.Snapshots) != 0 || len(there()) != 0 {
		t.Errorf("after removing them all: %v, %+v", there(), s.Status.Snapshots)
	}
	if err := te.refused(t, action(Share.Name(), docs, actionDeleteSnapshots, nil)); !ErrNoSnapshotsLeft.Is(err) {
		t.Errorf("removing snapshots of a share with none: %v", err)
	}
	if err := te.refused(t, action(Share.Name(), docs, actionDeleteSnapshots, DeleteSnapshotsInput{Names: []string{"../data"}})); !ErrNotASnapshot.Is(err) {
		t.Errorf("removing what isn't a snapshot: %v", err)
	}
	for _, bad := range []SnapshotNamesInput{{Path: dir}, {Path: dir, Names: []string{"GMT-x"}}, {Path: "/mnt/racksail/tank", Names: names[:1]}} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}
