package backups

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// dated is something kept by a retention: a backup or a snapshot, by its
// ID and when it was taken.
type dated struct {
	ID   string
	Time time.Time
}

// keepOf returns what a retention keeps of a set, as restic's forget does:
// the newest Last, and the newest of each of the last hours, days, weeks,
// months and years for as many as each says. A retention that keeps
// nothing in particular keeps the newest, so a mistake never empties a
// set.
func keepOf(list []dated, keep Retention) map[string]bool {
	newest := slices.Clone(list)
	sort.SliceStable(newest, func(i, j int) bool { return newest[i].Time.After(newest[j].Time) })
	kept := map[string]bool{}
	for i := 0; i < keep.Last && i < len(newest); i++ {
		kept[newest[i].ID] = true
	}
	buckets := []struct {
		n   int
		key func(time.Time) string
	}{
		{keep.Hourly, func(t time.Time) string { return t.Format("2006-01-02 15") }},
		{keep.Daily, func(t time.Time) string { return t.Format("2006-01-02") }},
		{keep.Weekly, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprintf("%d-%02d", y, w) }},
		{keep.Monthly, func(t time.Time) string { return t.Format("2006-01") }},
		{keep.Yearly, func(t time.Time) string { return t.Format("2006") }},
	}
	for _, b := range buckets {
		seen := map[string]bool{}
		for _, s := range newest {
			if len(seen) >= b.n {
				break
			}
			k := b.key(s.Time.UTC())
			if seen[k] {
				continue
			}
			seen[k] = true
			kept[s.ID] = true
		}
	}
	if keep.Empty() && len(newest) > 0 {
		kept[newest[0].ID] = true
	}
	return kept
}
