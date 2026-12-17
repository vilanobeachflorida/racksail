package storage

import (
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestForecast(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	const tb = int64(1e12)
	var history []UsageSample
	// 10 GB a day for three weeks, on a 4 TB pool.
	for d := 20; d >= 0; d-- {
		history = addSample(history, UsageSample{Time: now.Add(-time.Duration(d) * 24 * time.Hour), UsedBytes: 2*tb - int64(d)*10e9, SizeBytes: 4 * tb})
	}
	f := forecast(history, now)
	if f.Samples != 21 || f.GrowthBytesPerDay != 10e9 {
		t.Fatalf("forecast = %+v", f)
	}
	if f.DaysToFull == nil || *f.DaysToFull != 200 || !f.FullAt.Equal(now.Add(200*24*time.Hour)) {
		t.Fatalf("days to full = %v at %v", f.DaysToFull, f.FullAt)
	}
	// A pool that shrinks or stays never fills.
	flat := []UsageSample{{Time: now.Add(-48 * time.Hour), UsedBytes: tb, SizeBytes: 4 * tb}, {Time: now, UsedBytes: tb / 2, SizeBytes: 4 * tb}}
	if f := forecast(flat, now); f.DaysToFull != nil || f.GrowthBytesPerDay >= 0 {
		t.Fatalf("a shrinking pool: %+v", f)
	}
	// One day of measurements is too few, and older ones don't count.
	if f := forecast(history[len(history)-1:], now); f.DaysToFull != nil || f.Samples != 1 {
		t.Fatalf("one sample: %+v", f)
	}
	old := []UsageSample{{Time: now.Add(-60 * 24 * time.Hour), UsedBytes: 0, SizeBytes: tb}, {Time: now, UsedBytes: tb / 2, SizeBytes: tb}}
	if f := forecast(old, now); f.Samples != 1 || f.DaysToFull != nil {
		t.Fatalf("an old sample: %+v", f)
	}
	// A huge pool growing a byte a day fills after a century at most, not
	// at a date past what time can count.
	slow := []UsageSample{{Time: now.Add(-48 * time.Hour), UsedBytes: 1, SizeBytes: 1 << 62}, {Time: now, UsedBytes: 3, SizeBytes: 1 << 62}}
	f = forecast(slow, now)
	if f.DaysToFull == nil || *f.DaysToFull != maxForecastDays || f.FullAt == nil || f.FullAt.Before(now) || f.FullAt.Year() > now.Year()+101 {
		t.Fatalf("a slow pool: %+v", f)
	}
}

func TestAddSample(t *testing.T) {
	day := time.Date(2026, 10, 1, 1, 0, 0, 0, time.UTC)
	h := addSample(nil, UsageSample{Time: day, UsedBytes: 1})
	h = addSample(h, UsageSample{Time: day.Add(20 * time.Hour), UsedBytes: 2})
	if len(h) != 1 || h[0].UsedBytes != 2 {
		t.Fatalf("a later measurement the same day: %+v", h)
	}
	for i := 1; i <= historyDays+10; i++ {
		h = addSample(h, UsageSample{Time: day.Add(time.Duration(i) * 24 * time.Hour), UsedBytes: int64(i)})
	}
	if len(h) != historyDays || h[len(h)-1].UsedBytes != historyDays+10 {
		t.Fatalf("history = %d samples, last %+v", len(h), h[len(h)-1])
	}
}

func TestDefaultSlots(t *testing.T) {
	got := defaultSlots([]PoolDisk{
		{Serial: "a", Role: RoleData}, {Serial: "b", Role: RoleParity}, {Serial: "c", Role: RoleData, Slot: "disk1"}, {Serial: "d", Role: RoleData},
	})
	want := map[string]string{"a": "disk2", "b": "parity1", "c": "disk1", "d": "disk3"}
	for _, d := range got {
		if want[d.Serial] != d.Slot {
			t.Errorf("%s got the slot %s, want %s", d.Serial, d.Slot, want[d.Serial])
		}
	}
}

func TestMDUUID(t *testing.T) {
	a, b := mdUUID("pool_a"), mdUUID("pool_b")
	if !system.ValidMDUUID(a) || a == b || a != mdUUID("pool_a") {
		t.Fatalf("mdUUID: %s %s", a, b)
	}
}

func TestRedundancy(t *testing.T) {
	for _, c := range []struct {
		typ, layout  string
		data, parity int
		want         int
	}{
		{TypeBtrfs, "single", 3, 0, 0},
		{TypeBtrfs, "raid1", 2, 0, 1},
		{TypeBtrfs, "raid1c3", 3, 0, 2},
		{TypeMD, "raid5", 4, 0, 1},
		{TypeMD, "raid6", 5, 0, 2},
		{TypeZFS, "mirror", 3, 0, 2},
		{TypeZFS, "raidz2", 6, 0, 2},
		{TypeParity, "", 5, 2, 2},
	} {
		if got := redundancy(c.typ, c.layout, c.data, c.parity); got != c.want {
			t.Errorf("redundancy(%s %s, %d data, %d parity) = %d, want %d", c.typ, c.layout, c.data, c.parity, got, c.want)
		}
	}
	if p := btrfsProfiles("single", 1); p.Metadata != "dup" {
		t.Errorf("one disk keeps two copies of its metadata: %+v", p)
	}
	if p := btrfsProfiles("single", 2); p.Metadata != "raid1" {
		t.Errorf("two disks mirror their metadata: %+v", p)
	}
	if v := zfsVdevs("single", []string{"a", "b"}); len(v) != 2 || v[0].Type != "disk" {
		t.Errorf("single disks: %+v", v)
	}
	// A pool taken in can lose what its groups of devices can.
	mirrors := &system.ZPool{Vdevs: []system.ZVdev{
		{Type: "mirror", Devices: make([]system.ZDevice, 3)},
		{Type: "mirror", Devices: make([]system.ZDevice, 2)},
	}}
	if n := zpoolRedundancy(mirrors); n != 1 {
		t.Errorf("two mirrors keep their data through %d failures", n)
	}
	if l := zpoolLayout(*mirrors); l != "mirror" {
		t.Errorf("two mirrors are laid out as %q", l)
	}
	if l := zpoolLayout(system.ZPool{Vdevs: []system.ZVdev{{Type: "raidz2"}, {Type: "mirror"}}}); l != "" {
		t.Errorf("mixed groups are laid out as %q", l)
	}
	if n := btrfsRedundancy(system.BtrfsProfiles{Data: "single", Metadata: "raid1"}); n != 0 {
		t.Errorf("single data keeps through %d failures", n)
	}
	if n := btrfsRedundancy(system.BtrfsProfiles{Data: "raid1c3", Metadata: "raid1c3"}); n != 2 {
		t.Errorf("three copies keep through %d failures", n)
	}
}

func TestAdoptedName(t *testing.T) {
	for in, want := range map[string]string{"cache": "cache", "Cache-SSD": "cache_ssd", "2nd": "p2nd", "": "p"} {
		if got := adoptedName(capabilities.AdoptRequest{Pool: capabilities.PoolItem{Name: in}}); got != want {
			t.Errorf("adoptedName(%q) = %q, want %q", in, got, want)
		}
		if got := adoptedName(capabilities.AdoptRequest{Pool: capabilities.PoolItem{Name: in}}); !poolNamePattern.MatchString(got) {
			t.Errorf("adoptedName(%q) = %q, which no pool may be called", in, got)
		}
	}
}

func TestFreePoolName(t *testing.T) {
	long := strings.Repeat("a", 32)
	var pools []*store.Object[PoolSpec, PoolStatus]
	for _, name := range []string{"cache", "cache2", long} {
		pools = append(pools, &store.Object[PoolSpec, PoolStatus]{Spec: PoolSpec{Name: name}})
	}
	for in, want := range map[string]string{"array": "array", "cache": "cache3", long: long[:31] + "2"} {
		if got := freePoolName(in, pools); got != want || !poolNamePattern.MatchString(got) {
			t.Errorf("freePoolName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVolumeLocation(t *testing.T) {
	pool := PoolSpec{Name: "tank"}
	spec := VolumeSpec{Name: "data", Purpose: capabilities.VolumeApp}
	if got := volumeLocation(pool, "app_1", spec); got != "/mnt/racksail/tank/apps/app_1/data" {
		t.Errorf("an app's volume: %s", got)
	}
	spec.Kept, spec.KeptFrom = true, store.ID("app_1")
	if got := volumeLocation(pool, "", spec); got != "/mnt/racksail/tank/apps/app_1/data" {
		t.Errorf("a kept volume moved to %s", got)
	}
	spec.Existing = "/mnt/racksail/tank/old"
	if got := volumeLocation(pool, "", spec); got != spec.Existing {
		t.Errorf("a volume of data in place: %s", got)
	}
}
