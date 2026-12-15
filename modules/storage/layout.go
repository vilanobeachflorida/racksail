package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Pool types.
const (
	TypeBtrfs  = system.PoolBtrfs
	TypeMD     = system.PoolMD
	TypeZFS    = system.PoolZFS
	TypeParity = system.PoolParity
)

// Roles of a pool's disks.
const (
	RoleData   = "data"
	RoleParity = "parity"
	RoleSpare  = "spare"
)

var (
	// Pool names and slots carry no dash, which the names of their mount
	// units would escape.
	poolNamePattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,31}$`)
	slotPattern     = lazyregexp.New(`^[a-z][a-z0-9_]{0,15}$`)
	volumeNameRe    = lazyregexp.New(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
)

// layouts lists the layouts each type of pool takes, with the fewest disks
// each needs.
var layouts = map[string]map[string]int{
	TypeBtrfs:  {"single": 1, "raid1": 2, "raid1c3": 3, "raid10": 4},
	TypeMD:     {"raid1": 2, "raid5": 3, "raid6": 4, "raid10": 4},
	TypeZFS:    {"single": 1, "mirror": 2, "raidz1": 3, "raidz2": 4, "raidz3": 5},
	TypeParity: {"": 1},
}

// minDisks is the fewest data disks a layout takes.
func minDisks(poolType, layout string) (int, bool) {
	n, ok := layouts[poolType][layout]
	return n, ok
}

// redundancy is how many disks a pool can lose and keep its data.
func redundancy(poolType, layout string, data, parity int) int {
	switch poolType {
	case TypeBtrfs:
		switch layout {
		case "raid1", "raid10":
			return 1
		case "raid1c3":
			return 2
		}
	case TypeMD:
		return system.MDRedundancy(layout, data)
	case TypeZFS:
		switch layout {
		case "mirror":
			return data - 1
		case "raidz1":
			return 1
		case "raidz2":
			return 2
		case "raidz3":
			return 3
		}
	case TypeParity:
		return parity
	}
	return 0
}

// zpoolRedundancy is how many disks a ZFS pool can lose: as many as its
// weakest group of devices can.
func zpoolRedundancy(z *system.ZPool) int {
	least := -1
	for _, v := range z.Vdevs {
		n := 0
		switch v.Type {
		case "mirror":
			n = len(v.Devices) - 1
		case "raidz1":
			n = 1
		case "raidz2":
			n = 2
		case "raidz3":
			n = 3
		}
		if least < 0 || n < least {
			least = n
		}
	}
	return max(least, 0)
}

// zpoolLayout is the layout a ZFS pool's groups of devices make, as a pool
// here names it, or empty when they differ.
func zpoolLayout(z system.ZPool) string {
	layout := ""
	for _, v := range z.Vdevs {
		t := v.Type
		if t == "disk" {
			t = "single"
		}
		if layout != "" && layout != t {
			return ""
		}
		layout = t
	}
	return layout
}

// btrfsRedundancy is how many disks a Btrfs filesystem can lose: as many
// as the weaker of its data's and its metadata's profiles can.
func btrfsRedundancy(p system.BtrfsProfiles) int {
	of := func(profile string) int {
		switch profile {
		case "raid1", "raid10", "raid5":
			return 1
		case "raid1c3", "raid6":
			return 2
		case "raid1c4":
			return 3
		}
		return 0
	}
	if p.Metadata == "" {
		return of(p.Data)
	}
	return min(of(p.Data), of(p.Metadata))
}

// btrfsProfiles are the data and metadata profiles of a Btrfs layout.
func btrfsProfiles(layout string, disks int) system.BtrfsProfiles {
	switch layout {
	case "raid1", "raid10":
		return system.BtrfsProfiles{Data: layout, Metadata: "raid1"}
	case "raid1c3":
		return system.BtrfsProfiles{Data: "raid1c3", Metadata: "raid1c3"}
	}
	if disks > 1 {
		return system.BtrfsProfiles{Data: "single", Metadata: "raid1"}
	}
	return system.BtrfsProfiles{Data: "single", Metadata: "dup"}
}

// btrfsTarget is what a Btrfs pool keeps once it is left with left disks:
// the profiles it has, but for metadata that needs more disks, which steps
// down to what they keep, as far as dup on one disk. Data keeps its
// profile, and a pool whose data needs more disks than are left can't let
// them go before its layout changes.
func btrfsTarget(have system.BtrfsProfiles, left int) (system.BtrfsProfiles, bool) {
	if left < 1 || system.BtrfsMinDevices(have.Data) > left {
		return system.BtrfsProfiles{}, false
	}
	down := map[string]string{"raid1c4": "raid1c3", "raid1c3": "raid1", "raid10": "raid1", "raid1": "dup"}
	meta := have.Metadata
	for system.BtrfsMinDevices(meta) > left {
		next, ok := down[meta]
		if !ok {
			return system.BtrfsProfiles{}, false
		}
		meta = next
	}
	return system.BtrfsProfiles{Data: have.Data, Metadata: meta}, true
}

// btrfsHeadroom is the room a Btrfs pool needs beyond its data to move it
// between its disks: chunks move a gigabyte at a time, and metadata grows
// with what moves.
func btrfsHeadroom(used int64) int64 { return max(2<<30, used/100) }

// zfsVdevs groups a pool's devices as its layout says.
func zfsVdevs(layout string, devices []string) []system.ZVdevSpec {
	switch layout {
	case "mirror", "raidz1", "raidz2", "raidz3":
		return []system.ZVdevSpec{{Type: layout, Devices: devices}}
	}
	out := make([]system.ZVdevSpec, 0, len(devices))
	for _, d := range devices {
		out = append(out, system.ZVdevSpec{Type: "disk", Devices: []string{d}})
	}
	return out
}

// poolMount is where a pool is mounted.
func poolMount(name string) string { return system.DataDisksDir + "/" + name }

// memberMountName is the name a parity pool's disk is mounted by, below
// /mnt/racksail: the pool's name and the disk's slot, with a dot no pool's
// name has, so the two never meet.
func memberMountName(pool, slot string) string { return pool + "." + slot }

// arrayMountName is a parity pool's disks joined without its cache, where
// the mover puts what the cache held.
func arrayMountName(pool string) string { return pool + ".array" }

var cryptChars = lazyregexp.New(`[^a-z0-9_.-]`)

// cryptName is the name an encrypted disk of a pool opens as under
// /dev/mapper: the pool's name and the disk's serial, so a disk replacing
// another never takes its name.
func cryptName(pool, serial string) string {
	name := "racksail-" + pool + "-" + cryptChars.ReplaceAllString(strings.ToLower(serial), "_")
	if len(name) > 100 {
		name = name[:100]
	}
	return name
}

// zpoolName is the ZFS pool an imported data disk formatted with ZFS is.
func zpoolName(d PoolDisk) string {
	if d.ZPool != "" {
		return d.ZPool
	}
	return d.Slot
}

// cacheDir is where a pool's cache keeps its files on the cache pool.
func cacheDir(cachePool, pool string) string { return poolMount(cachePool) + "/.cache/" + pool }

// mdUUID is the UUID a pool's array gets, chosen from the pool's ID so a
// plan knows its link under /dev/disk before the array exists.
func mdUUID(id store.ID) string {
	sum := sha256.Sum256([]byte("md:" + string(id)))
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + ":" + h[8:16] + ":" + h[16:24] + ":" + h[24:32]
}

// fsLabel is the label of the filesystem a pool makes on a device.
func fsLabel(pool store.ID, slot string) string {
	return system.FilesystemLabel(string(pool) + "/" + slot)
}

// memberDevice names a disk, or one of its partitions, by its link under
// /dev/disk/by-id.
func memberDevice(byID string, partition int) string {
	if partition > 0 {
		return byID + "-part" + strconv.Itoa(partition)
	}
	return byID
}

// findFact finds a disk by its serial among what the server says of its
// disks. A pool formats what it finds, so it has to be the one disk that is
// meant, and not another: some USB docks give every disk in them the same
// serial. Nor are the disks gone when the server says it has none at all,
// since it runs from one: they couldn't be listed.
func findFact(facts system.MachineFacts, serial string) (system.DiskFact, error) {
	if len(facts.Disks) == 0 {
		return system.DiskFact{}, ErrDisksUnread.New()
	}
	var found []system.DiskFact
	for _, d := range facts.Disks {
		if d.Serial == serial {
			found = append(found, d)
		}
	}
	switch len(found) {
	case 0:
		return system.DiskFact{}, ErrDiskMissing.New("serial", serial)
	case 1:
		return found[0], nil
	}
	return system.DiskFact{}, ErrSameSerial.New("serial", serial)
}

// defaultSlots names a parity pool's disks that have no slot: disk1 and on
// for data, parity1 and on for parity.
func defaultSlots(disks []PoolDisk) []PoolDisk {
	out := slices.Clone(disks)
	used := map[string]bool{}
	for _, d := range out {
		if d.Slot != "" {
			used[d.Slot] = true
		}
	}
	next := map[string]int{}
	for i := range out {
		if out[i].Slot != "" {
			continue
		}
		prefix := "disk"
		switch out[i].Role {
		case RoleParity:
			prefix = "parity"
		case RoleSpare:
			prefix = "spare"
		}
		for {
			next[prefix]++
			slot := prefix + strconv.Itoa(next[prefix])
			if !used[slot] {
				out[i].Slot, used[slot] = slot, true
				break
			}
		}
	}
	return out
}

// UsageSample is a pool's space at a time.
type UsageSample struct {
	Time      time.Time `json:"time" doc:"When it was measured"`
	UsedBytes int64     `json:"usedBytes" doc:"What the pool's data took, in bytes"`
	SizeBytes int64     `json:"sizeBytes" doc:"The pool's size, in bytes"`
}

// historyDays is how long a pool's usage is kept, a sample a day.
const historyDays = 120

// addSample records a measurement, one a day: a later one the same day
// replaces it.
func addSample(history []UsageSample, s UsageSample) []UsageSample {
	out := slices.Clone(history)
	day := s.Time.UTC().Truncate(24 * time.Hour)
	if n := len(out); n > 0 && out[n-1].Time.UTC().Truncate(24*time.Hour).Equal(day) {
		out[n-1] = s
	} else {
		out = append(out, s)
	}
	if len(out) > historyDays {
		out = out[len(out)-historyDays:]
	}
	return out
}

// Forecast says when a pool fills, at the pace it has grown.
type Forecast struct {
	// GrowthBytesPerDay is how fast the pool's data grew over the last
	// month; negative when it shrank.
	GrowthBytesPerDay int64 `json:"growthBytesPerDay" doc:"How fast the pool's data grew over the last 30 days, in bytes a day"`
	// DaysToFull is how many days are left at that pace; left out when it
	// isn't growing.
	DaysToFull *int `json:"daysToFull,omitempty" doc:"How many days are left before the pool is full at that pace; left out while it isn't growing"`
	// FullAt is when that is.
	FullAt *time.Time `json:"fullAt,omitempty" doc:"When the pool would be full at that pace"`
	// Samples is how many daily measurements the forecast rests on.
	Samples int `json:"samples" doc:"How many daily measurements the forecast rests on"`
}

// forecastWindow is how far back a forecast looks.
const forecastWindow = 30 * 24 * time.Hour

// forecast fits a line to the last month's samples by least squares.
func forecast(history []UsageSample, now time.Time) Forecast {
	var pts []UsageSample
	for _, s := range history {
		if now.Sub(s.Time) <= forecastWindow {
			pts = append(pts, s)
		}
	}
	f := Forecast{Samples: len(pts)}
	if len(pts) < 2 || pts[len(pts)-1].Time.Sub(pts[0].Time) < 24*time.Hour {
		return f
	}
	var sx, sy, sxx, sxy float64
	t0 := pts[0].Time
	for _, p := range pts {
		x := p.Time.Sub(t0).Hours() / 24
		y := float64(p.UsedBytes)
		sx, sy, sxx, sxy = sx+x, sy+y, sxx+x*x, sxy+x*y
	}
	n := float64(len(pts))
	den := n*sxx - sx*sx
	if den == 0 {
		return f
	}
	slope := (n*sxy - sx*sy) / den
	f.GrowthBytesPerDay = int64(math.Round(slope))
	last := pts[len(pts)-1]
	if slope <= 0 || last.SizeBytes <= 0 {
		return f
	}
	// A pool that grows very slowly would fill after time.Duration can
	// count; a century says as much.
	left := math.Floor(float64(last.SizeBytes-last.UsedBytes) / slope)
	days := int(min(max(left, 0), maxForecastDays))
	at := last.Time.Add(time.Duration(days) * 24 * time.Hour).UTC()
	f.DaysToFull, f.FullAt = &days, &at
	return f
}

// maxForecastDays is the furthest a forecast looks.
const maxForecastDays = 36500

// humanBytes writes a size for messages.
func humanBytes(b int64) string {
	const unit = 1000
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "kMGTPE"[exp])
}

// volumePath is where a volume is: below its pool, by what it is for, the
// resource it was made for, when there is one, and its name.
func volumePath(pool, purpose string, owner store.ID, name string) string {
	dir := poolMount(pool) + "/" + purpose + "s"
	if owner != "" {
		dir += "/" + string(owner)
	}
	return dir + "/" + name
}

// volumeDataset is a ZFS volume's dataset, below its pool as its path is.
func volumeDataset(pool, path string) string {
	return pool + strings.TrimPrefix(path, poolMount(pool))
}

// snapshotDir is where a Btrfs volume's snapshots go.
func snapshotDir(pool string, volume store.ID) string {
	return poolMount(pool) + "/.snapshots/" + string(volume)
}
