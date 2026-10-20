package shares

import (
	"path"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

// snapshotLayout names a share's snapshots the way shadow_copy2's format
// in smb.conf reads them, in UTC, so Windows lists them as previous
// versions with the right times.
const snapshotLayout = "@GMT-2006.01.02-15.04.05"

// snapshotName is the name of a snapshot taken at t.
func snapshotName(t time.Time) string { return t.UTC().Format(snapshotLayout) }

// snapshotTime reads a snapshot's name back; false for names the module
// didn't give.
func snapshotTime(name string) (time.Time, bool) {
	t, err := time.ParseInLocation(snapshotLayout, name, time.UTC)
	return t, err == nil
}

// snapshotEvery is how far apart a schedule takes snapshots.
func snapshotEvery(schedule string) time.Duration {
	switch schedule {
	case ScheduleHourly:
		return time.Hour
	case ScheduleWeekly:
		return 7 * 24 * time.Hour
	}
	return 24 * time.Hour
}

// snapshotDue reports whether a share's next snapshot is due, given the
// newest one's name; a share without snapshots is due at once.
func snapshotDue(s Snapshots, names []string, now time.Time) bool {
	if !s.Enabled {
		return false
	}
	var newest time.Time
	for _, n := range names {
		if t, ok := snapshotTime(n); ok && t.After(newest) {
			newest = t
		}
	}
	// A minute's slack keeps a timer that fires a little early from
	// skipping a whole period.
	return newest.IsZero() || now.Sub(newest) >= snapshotEvery(s.schedule())-time.Minute
}

// snapshotsToPrune returns the snapshots past how many the share keeps,
// oldest first. Names the module didn't give are never pruned.
func snapshotsToPrune(s Snapshots, names []string) []string {
	var ours []string
	for _, n := range names {
		if _, ok := snapshotTime(n); ok {
			ours = append(ours, n)
		}
	}
	// The layout sorts by time.
	slices.Sort(ours)
	keep := s.keep()
	if !s.Enabled {
		keep = 0
	}
	if len(ours) <= keep {
		return nil
	}
	return ours[:len(ours)-keep]
}

// snapshotSteps take a share's next snapshot when it is due and remove
// those past how many it keeps. existing are the names in its snapshot
// directory. Snapshots are read-only, so nobody changes a previous version.
func snapshotSteps(dataPath string, s Snapshots, existing []string, now time.Time) []agent.Step {
	dir := snapshotDir(dataPath)
	var steps []agent.Step
	names := existing
	if snapshotDue(s, existing, now) {
		name := snapshotName(now)
		steps = append(steps,
			agent.EnsureDir.Step(agent.EnsureDirInput{Path: dir, Mode: 0o755}),
			agent.CreateSnapshot.Step(agent.SnapshotInput{Source: dataPath, Dest: path.Join(dir, name), ReadOnly: true}))
		names = append(slices.Clone(existing), name)
	}
	for _, name := range snapshotsToPrune(s, names) {
		steps = append(steps, agent.DeleteSubvolume.Step(agent.SubvolumeInput{Path: path.Join(dir, name)}))
	}
	return steps
}
