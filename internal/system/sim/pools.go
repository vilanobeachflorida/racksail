package sim

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// mdArray is a software RAID array: running, or only the superblocks on
// its members, as after it was stopped or its disks were moved in.
type mdArray struct {
	Name        string     `json:"name"`
	UUID        string     `json:"uuid"`
	Level       string     `json:"level"`
	RaidDevices int        `json:"raidDevices"`
	HomeHost    string     `json:"homeHost"`
	Members     []mdMember `json:"members"`
	Running     bool       `json:"running"`
	ReadOnly    bool       `json:"readOnly,omitempty"`
	// Dev is the array's block device, kept while it is stopped so the
	// filesystem on it is still there when it is assembled again.
	Dev      *system.Disk `json:"dev"`
	Sync     *mdSync      `json:"sync,omitempty"`
	Mismatch int64        `json:"mismatch,omitempty"`
	// FSBytes is the size of the filesystem on the array once the array
	// grew past it, until the filesystem is grown too; 0 while it fills
	// the array.
	FSBytes int64 `json:"fsBytes,omitempty"`
}

type mdMember struct {
	// Device is the kernel's path of the disk or partition.
	Device string `json:"device"`
	Slot   int    `json:"slot"`
	State  string `json:"state"`
	// Missing members were pulled out of the server.
	Missing bool `json:"missing,omitempty"`
}

type mdSync struct {
	Action   string        `json:"action"`
	Started  time.Time     `json:"started"`
	Duration time.Duration `json:"duration"`
}

// syncDuration is how long the simulator takes to go over an array: a
// minute per terabyte, so development shows it move without waiting hours.
func syncDuration(size int64) time.Duration {
	return max(10*time.Second, time.Duration(size/1e12)*time.Minute)
}

func dashedUUID(mdUUID string) string {
	hex := strings.ReplaceAll(mdUUID, ":", "")
	if len(hex) != 32 {
		return mdUUID
	}
	return hex[:8] + "-" + hex[8:12] + "-" + hex[12:16] + "-" + hex[16:20] + "-" + hex[20:]
}

// arrayByName returns the array with a name, running ones first. The caller
// holds m.mu.
func (m *Machine) arrayByName(name string) *mdArray {
	name = strings.TrimPrefix(name, "/dev/md/")
	var found *mdArray
	for _, a := range m.arrays {
		if a.Name == name || (a.Dev != nil && a.Running && a.Dev.Path == name) {
			if a.Running {
				return a
			}
			found = a
		}
	}
	return found
}

// memberArray returns the array a device carries a superblock of. The
// caller holds m.mu.
func (m *Machine) memberArray(kernelPath string) (*mdArray, *mdMember) {
	for _, a := range m.arrays {
		for i := range a.Members {
			if a.Members[i].Device == kernelPath && a.Members[i].State != "removed" {
				return a, &a.Members[i]
			}
		}
	}
	return nil, nil
}

// arrayDevices returns the block devices of running arrays, which the
// disk inventory doesn't list but the device lookups find. The caller holds
// m.mu.
func (m *Machine) arrayDevices() []*system.Disk {
	var out []*system.Disk
	for _, a := range m.arrays {
		if a.Running && a.Dev != nil {
			out = append(out, a.Dev)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// arraySize is the usable size of an array of members of the given size.
func arraySize(level string, devices int, member int64) int64 {
	switch level {
	case "raid1":
		return member
	case "raid5":
		return int64(devices-1) * member
	case "raid6":
		return int64(devices-2) * member
	case "raid10":
		return int64(devices/2) * member
	}
	return 0
}

// settleArray finishes work whose time is up. The caller holds m.mu.
func (m *Machine) settleArray(a *mdArray) {
	if a.Sync == nil || m.now().Before(a.Sync.Started.Add(a.Sync.Duration)) {
		return
	}
	failing := false
	for i := range a.Members {
		mb := &a.Members[i]
		if mb.State == "rebuilding" {
			mb.State = "active"
		}
		if d, _ := m.findDevice(mb.Device); d != nil && m.health(d.Name).Failing {
			failing = true
		}
	}
	// A replaced member leaves once its copy is done.
	a.Members = slices.DeleteFunc(a.Members, func(mb mdMember) bool { return mb.State == "faulty" && !mb.Missing })
	if a.Sync.Action == "check" || a.Sync.Action == "repair" {
		a.Mismatch = 0
		if failing {
			a.Mismatch = 128
		}
	}
	a.Sync = nil
}

func (m *Machine) arrayView(a *mdArray) system.MDArray {
	m.settleArray(a)
	v := system.MDArray{
		Name: a.Name, UUID: a.UUID, Level: a.Level, RaidDevices: a.RaidDevices, HomeHost: a.HomeHost,
		ReadOnly: a.ReadOnly, MismatchSectors: a.Mismatch,
	}
	active := 0
	for _, mb := range a.Members {
		state := mb.State
		if mb.Missing {
			continue
		}
		if state == "active" {
			active++
		}
		v.Members = append(v.Members, system.MDMember{Device: mb.Device, Slot: mb.Slot, State: state})
	}
	sort.Slice(v.Members, func(i, j int) bool { return v.Members[i].Device < v.Members[j].Device })
	v.Degraded = active < a.RaidDevices
	switch {
	case !a.Running:
		v.State = "foreign"
	case a.Sync != nil && a.Sync.Action == "resync":
		v.State = "resyncing"
	case a.Sync != nil && a.Sync.Action == "recover":
		v.State = "recovering"
	case a.Sync != nil && a.Sync.Action == "reshape":
		v.State = "reshaping"
	case v.Degraded:
		v.State = "degraded"
	default:
		v.State = "clean"
	}
	if a.Running && a.Dev != nil {
		v.Device, v.SizeBytes, v.FSType, v.FSLabel, v.FSUUID = a.Dev.Path, a.Dev.SizeBytes, a.Dev.FSType, a.Dev.Label, a.Dev.UUID
	}
	v.SyncAction = "idle"
	if s := a.Sync; s != nil {
		v.SyncAction = s.Action
		v.SyncPercent = min(99.9, 100*float64(m.now().Sub(s.Started))/float64(s.Duration))
	}
	return v
}

type simRAID struct{ m *Machine }

func (r simRAID) Arrays(ctx context.Context) ([]system.MDArray, error) {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	out := []system.MDArray{}
	for _, a := range m.sortedArrays() {
		if a.Running {
			out = append(out, m.arrayView(a))
		}
	}
	return out, nil
}

func (r simRAID) Foreign(ctx context.Context) ([]system.MDArray, error) {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	out := []system.MDArray{}
	for _, a := range m.sortedArrays() {
		if a.Running {
			continue
		}
		v := m.arrayView(a)
		if len(v.Members) > 0 {
			out = append(out, v)
		}
	}
	return out, nil
}

func (m *Machine) sortedArrays() []*mdArray {
	out := make([]*mdArray, 0, len(m.arrays))
	for _, a := range m.arrays {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name || out[i].Name == out[j].Name && out[i].UUID < out[j].UUID
	})
	return out
}

// mdMinor picks the device number of an array that starts, from md127
// down, as mdadm does for named arrays. The caller holds m.mu.
func (m *Machine) mdMinor() string {
	used := map[string]bool{}
	for _, a := range m.arrays {
		if a.Running && a.Dev != nil {
			used[a.Dev.Name] = true
		}
	}
	for n := 127; n > 0; n-- {
		name := fmt.Sprintf("md%d", n)
		if !used[name] {
			return name
		}
	}
	return "md0"
}

// claimDevice checks a device is free to become part of an array or a
// pool, and returns its kernel path and size. The caller holds m.mu.
func (m *Machine) claimDevice(dev string) (string, int64, error) {
	d, p := m.findDevice(dev)
	if d == nil || slices.Contains(m.arrayDevices(), d) {
		return "", 0, notFound("device " + dev)
	}
	if err := m.deviceFree(dev); err != nil {
		return "", 0, err
	}
	kernel, size := d.Path, d.SizeBytes
	if p != nil {
		kernel, size = p.Path, p.SizeBytes
	} else if len(d.Partitions) > 0 {
		return "", 0, invalid("%s has partitions; wipe it first", d.Path)
	}
	if a, _ := m.memberArray(kernel); a != nil && a.Running {
		return "", 0, invalid("%s is in the running array %s", kernel, a.Name)
	}
	if pool := m.zpoolOf(kernel); pool != nil && pool.Imported {
		return "", 0, invalid("%s is in the ZFS pool %s", kernel, pool.Name)
	}
	return kernel, size, nil
}

func (r simRAID) Create(ctx context.Context, spec system.MDCreate) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "create", spec.Name); err != nil {
		return err
	}
	if a := m.arrayByName(spec.Name); a != nil && a.Running {
		return fmt.Errorf("array %s: %w", spec.Name, system.ErrExists)
	}
	a := &mdArray{Name: spec.Name, UUID: spec.UUID, Level: spec.Level, RaidDevices: len(spec.Devices), HomeHost: m.hostname, Running: true}
	var smallest int64
	for i, dev := range spec.Devices {
		kernel, size, err := m.claimDevice(dev)
		if err != nil {
			return err
		}
		if smallest == 0 || size < smallest {
			smallest = size
		}
		a.Members = append(a.Members, mdMember{Device: kernel, Slot: i, State: "active"})
	}
	for _, mb := range a.Members {
		m.setDeviceFS(mb.Device, "linux_raid_member", m.hostname+":"+spec.Name, dashedUUID(spec.UUID))
	}
	name := m.mdMinor()
	a.Dev = &system.Disk{
		Name: name, Path: "/dev/" + name, ByID: system.MDByID(spec.UUID), Model: "Linux software RAID " + spec.Level,
		SizeBytes: arraySize(spec.Level, len(spec.Devices), smallest), Transport: "md",
	}
	a.Sync = &mdSync{Action: "resync", Started: m.now(), Duration: syncDuration(a.Dev.SizeBytes)}
	m.arrays[spec.UUID] = a
	m.logLocked("", "kernel", 0, system.PriorityInfo, fmt.Sprintf("md/%s: %s array %s started with %d devices", name, spec.Level, spec.Name, len(spec.Devices)))
	return nil
}

func (r simRAID) Assemble(ctx context.Context, uuid, name string, readOnly bool) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "assemble", uuid); err != nil {
		return err
	}
	a, ok := m.arrays[uuid]
	if !ok {
		return notFound("an array with UUID " + uuid)
	}
	if a.Running {
		return fmt.Errorf("array %s: %w", a.Name, system.ErrExists)
	}
	present := 0
	for _, mb := range a.Members {
		if !mb.Missing && mb.State == "active" {
			present++
		}
	}
	if present < a.RaidDevices-system.MDRedundancy(a.Level, a.RaidDevices) {
		return invalid("only %d of the %d members of %s are here", present, a.RaidDevices, a.Name)
	}
	if name != "" {
		if !system.ValidMDName(name) {
			return invalid("array name %q", name)
		}
		a.Name = name
	}
	if a.Dev == nil {
		var smallest int64
		for _, mb := range a.Members {
			if s := m.deviceSize(mb.Device); smallest == 0 || s < smallest {
				smallest = s
			}
		}
		a.Dev = &system.Disk{SizeBytes: arraySize(a.Level, a.RaidDevices, smallest), Transport: "md", ByID: system.MDByID(uuid)}
	}
	dev := m.mdMinor()
	a.Dev.Name, a.Dev.Path, a.Dev.Model = dev, "/dev/"+dev, "Linux software RAID "+a.Level
	a.Running, a.ReadOnly = true, readOnly
	return nil
}

func (r simRAID) SetReadOnly(ctx context.Context, name string, readOnly bool) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "set_read_only", name); err != nil {
		return err
	}
	a := m.arrayByName(name)
	if a == nil || !a.Running {
		return notFound("array " + name)
	}
	if readOnly && len(m.mountPointsOf(a.Dev.Path)) > 0 {
		return invalid("array %s is mounted", name)
	}
	a.ReadOnly = readOnly
	return nil
}

func (r simRAID) Stop(ctx context.Context, name string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "stop", name); err != nil {
		return err
	}
	a := m.arrayByName(name)
	if a == nil || !a.Running {
		return notFound("array " + name)
	}
	if mps := m.mountPointsOf(a.Dev.Path); len(mps) > 0 {
		return invalid("array %s is mounted at %s", name, strings.Join(mps, ", "))
	}
	a.Running, a.Sync = false, nil
	return nil
}

// runningArray returns a running array that isn't read-only. The caller
// holds m.mu.
// arrayOfDevice returns the running array whose block device dev names.
// The caller holds m.mu.
func (m *Machine) arrayOfDevice(dev string) *mdArray {
	d, p := m.findDevice(dev)
	if d == nil || p != nil {
		return nil
	}
	for _, a := range m.arrays {
		if a.Running && a.Dev == d {
			return a
		}
	}
	return nil
}

// filesystemSize is the size of the filesystem on dev: the device's, but
// for an array that grew since its filesystem was made. The caller holds
// m.mu.
func (m *Machine) filesystemSize(dev string) int64 {
	if a := m.arrayOfDevice(dev); a != nil && a.FSBytes > 0 {
		return a.FSBytes
	}
	return m.deviceSize(dev)
}

// arrayMountedAt returns a running array that is mounted at mount. The
// caller holds m.mu.
func (m *Machine) arrayMountedAt(name, mount string) (*mdArray, error) {
	a := m.arrayByName(name)
	if a == nil || !a.Running || a.Dev == nil {
		return nil, notFound("array " + name)
	}
	m.settleArray(a)
	mt, ok := m.mountOf(mount)
	if !ok || mt.Target != mount || m.arrayOfDevice(mt.Source) != a {
		return nil, invalid("array %s isn't mounted at %s", name, mount)
	}
	return a, nil
}

func (r simRAID) FilesystemRoom(ctx context.Context, name, mount string) (int64, error) {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return 0, err
	}
	defer m.mu.Unlock()
	a, err := m.arrayMountedAt(name, mount)
	if err != nil {
		return 0, err
	}
	if a.FSBytes == 0 || (a.Dev.FSType != "xfs" && a.Dev.FSType != "ext4") {
		return 0, nil
	}
	return max(0, a.Dev.SizeBytes-a.FSBytes), nil
}

func (r simRAID) GrowFilesystem(ctx context.Context, name, mount string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "grow-filesystem", name); err != nil {
		return err
	}
	a, err := m.arrayMountedAt(name, mount)
	if err != nil {
		return err
	}
	if a.ReadOnly {
		return invalid("array %s is read-only", name)
	}
	if a.Dev.FSType != "xfs" && a.Dev.FSType != "ext4" {
		return invalid("a %s filesystem on array %s", a.Dev.FSType, name)
	}
	a.FSBytes = 0
	m.changed()
	return nil
}

func (m *Machine) runningArray(name string) (*mdArray, error) {
	a := m.arrayByName(name)
	if a == nil || !a.Running {
		return nil, notFound("array " + name)
	}
	if a.ReadOnly {
		return nil, invalid("array %s is read-only", name)
	}
	m.settleArray(a)
	return a, nil
}

func (r simRAID) Add(ctx context.Context, name, device string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "add", name+" "+device); err != nil {
		return err
	}
	a, err := m.runningArray(name)
	if err != nil {
		return err
	}
	kernel, size, err := m.claimDevice(device)
	if err != nil {
		return err
	}
	if size < m.memberSize(a) {
		return invalid("%s is smaller than the members of %s", kernel, a.Name)
	}
	m.setDeviceFS(kernel, "linux_raid_member", a.HomeHost+":"+a.Name, dashedUUID(a.UUID))
	slot := m.freeSlot(a)
	if slot < 0 {
		a.Members = append(a.Members, mdMember{Device: kernel, Slot: -1, State: "spare"})
		return nil
	}
	a.Members = append(a.Members, mdMember{Device: kernel, Slot: slot, State: "rebuilding"})
	a.Sync = &mdSync{Action: "recover", Started: m.now(), Duration: syncDuration(a.Dev.SizeBytes)}
	return nil
}

// memberSize is the size of an array's smallest active member. The caller
// holds m.mu.
func (m *Machine) memberSize(a *mdArray) int64 {
	var smallest int64
	for _, mb := range a.Members {
		if mb.Missing || mb.State == "spare" {
			continue
		}
		if s := m.deviceSize(mb.Device); s > 0 && (smallest == 0 || s < smallest) {
			smallest = s
		}
	}
	return smallest
}

// freeSlot returns a slot no active or rebuilding member fills, or -1.
func (m *Machine) freeSlot(a *mdArray) int {
	taken := map[int]bool{}
	for _, mb := range a.Members {
		if !mb.Missing && (mb.State == "active" || mb.State == "rebuilding") {
			taken[mb.Slot] = true
		}
	}
	for i := 0; i < a.RaidDevices; i++ {
		if !taken[i] {
			return i
		}
	}
	return -1
}

func (r simRAID) Remove(ctx context.Context, name, device string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "remove", name+" "+device); err != nil {
		return err
	}
	a, err := m.runningArray(name)
	if err != nil {
		return err
	}
	kernel, _, _ := m.kernelPath(device)
	if kernel == "" {
		kernel = device
	}
	i := slices.IndexFunc(a.Members, func(mb mdMember) bool { return mb.Device == kernel })
	if i < 0 {
		return notFound(device + " in array " + name)
	}
	mb := a.Members[i]
	if mb.State == "active" {
		active := 0
		for _, o := range a.Members {
			if o.State == "active" && !o.Missing {
				active++
			}
		}
		if active-1 < a.RaidDevices-system.MDRedundancy(a.Level, a.RaidDevices) {
			return invalid("taking %s out would leave %s without its data", kernel, name)
		}
	}
	a.Members = slices.Delete(a.Members, i, i+1)
	return nil
}

func (r simRAID) Replace(ctx context.Context, name, old, device string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "replace", name+" "+old+" "+device); err != nil {
		return err
	}
	a, err := m.runningArray(name)
	if err != nil {
		return err
	}
	oldKernel, _, _ := m.kernelPath(old)
	i := slices.IndexFunc(a.Members, func(mb mdMember) bool { return mb.Device == oldKernel || mb.Device == old })
	if i < 0 {
		return notFound(old + " in array " + name)
	}
	kernel, size, err := m.claimDevice(device)
	if err != nil {
		return err
	}
	if size < m.memberSize(a) {
		return invalid("%s is smaller than the members of %s", kernel, a.Name)
	}
	m.setDeviceFS(kernel, "linux_raid_member", a.HomeHost+":"+a.Name, dashedUUID(a.UUID))
	slot := a.Members[i].Slot
	a.Members[i].State = "faulty"
	a.Members = append(a.Members, mdMember{Device: kernel, Slot: slot, State: "rebuilding"})
	a.Sync = &mdSync{Action: "recover", Started: m.now(), Duration: syncDuration(a.Dev.SizeBytes)}
	return nil
}

func (r simRAID) Grow(ctx context.Context, name string, devices int, level string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "grow", name); err != nil {
		return err
	}
	a, err := m.runningArray(name)
	if err != nil {
		return err
	}
	if level == "" {
		level = a.Level
	}
	if devices < a.RaidDevices && level == "raid1" && a.Level == "raid1" && devices >= system.MDMinDevices(level) {
		// Like the kernel, a mirror only gives up places nobody holds, and
		// moves its members into the places it keeps.
		var inUse []int
		for i, mb := range a.Members {
			if mb.Slot >= 0 && mb.State != "faulty" && mb.State != "spare" {
				inUse = append(inUse, i)
			}
		}
		if len(inUse) > devices {
			return invalid("%s still has %d members in use", name, len(inUse))
		}
		for slot, i := range inUse {
			a.Members[i].Slot = slot
		}
		a.RaidDevices = devices
		return nil
	}
	if system.MDMinDevices(level) == 0 || devices < system.MDMinDevices(level) || devices < a.RaidDevices {
		return invalid("%s can't grow to %d %s members", name, devices, level)
	}
	available := 0
	for _, mb := range a.Members {
		if !mb.Missing && mb.State != "faulty" {
			available++
		}
	}
	if available < devices {
		return invalid("%s has %d members for %d places; add spares first", name, available, devices)
	}
	slot := a.RaidDevices
	for i := range a.Members {
		if a.Members[i].State == "spare" && slot < devices {
			a.Members[i].Slot, a.Members[i].State = slot, "rebuilding"
			slot++
		}
	}
	a.RaidDevices, a.Level = devices, level
	if a.Dev.FSType != "" && a.FSBytes == 0 {
		// The filesystem keeps its size until it is grown onto the array.
		a.FSBytes = a.Dev.SizeBytes
	}
	a.Dev.SizeBytes = arraySize(level, devices, m.memberSize(a))
	a.Sync = &mdSync{Action: "reshape", Started: m.now(), Duration: syncDuration(a.Dev.SizeBytes)}
	return nil
}

func (r simRAID) Action(ctx context.Context, name, action string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "action", name+" "+action); err != nil {
		return err
	}
	a, err := m.runningArray(name)
	if err != nil {
		return err
	}
	switch action {
	case "idle":
		if a.Sync != nil && (a.Sync.Action == "check" || a.Sync.Action == "repair") {
			a.Sync = nil
		}
		return nil
	case "check", "repair":
	default:
		return invalid("array action %q", action)
	}
	if a.Sync != nil {
		return invalid("array %s is busy with a %s", name, a.Sync.Action)
	}
	a.Sync = &mdSync{Action: action, Started: m.now(), Duration: syncDuration(a.Dev.SizeBytes)}
	return nil
}

func (r simRAID) Zero(ctx context.Context, device string) error {
	m := r.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("raid", "zero", device); err != nil {
		return err
	}
	kernel, _, ok := m.kernelPath(device)
	if !ok {
		return notFound("device " + device)
	}
	if a, _ := m.memberArray(kernel); a != nil {
		if a.Running {
			return invalid("%s is in the running array %s", kernel, a.Name)
		}
		a.Members = slices.DeleteFunc(a.Members, func(mb mdMember) bool { return mb.Device == kernel })
		if len(a.Members) == 0 {
			delete(m.arrays, a.UUID)
		}
	}
	if d, p := m.findDevice(kernel); (p != nil && p.FSType == "linux_raid_member") || (p == nil && d != nil && d.FSType == "linux_raid_member") {
		m.setDeviceFS(kernel, "", "", "")
	}
	return nil
}

// zpool is a simulated ZFS pool.
type zpool struct {
	Name       string                `json:"name"`
	GUID       string                `json:"guid"`
	Vdevs      []zvdev               `json:"vdevs"`
	Imported   bool                  `json:"imported"`
	ReadOnly   bool                  `json:"readOnly,omitempty"`
	Datasets   map[string]*zdataset  `json:"datasets"`
	Scan       system.ZPoolScan      `json:"scan,omitzero"`
	ScanStart  time.Time             `json:"scanStart,omitzero"`
	ScanEnds   time.Time             `json:"scanEnds,omitzero"`
	Snapshots  map[string]*zsnapshot `json:"snapshots,omitempty"`
	ReplaceOld map[string]string     `json:"replacing,omitempty"`
}

type zvdev struct {
	Type    string `json:"type"`
	Devices []zdev `json:"devices"`
}

type zdev struct {
	// Path is how the pool names the device; Kernel the device's path.
	Path    string `json:"path"`
	Kernel  string `json:"kernel"`
	Missing bool   `json:"missing,omitempty"`
}

type zdataset struct {
	Props   map[string]string `json:"props"`
	Created time.Time         `json:"created"`
}

// zsnapshot keeps the files of a dataset as they were, by path below its
// mount point.
type zsnapshot struct {
	Dataset string              `json:"dataset"`
	Name    string              `json:"name"`
	Created time.Time           `json:"created"`
	Files   map[string]fileJSON `json:"files"`
}

// mokState is where the key DKMS signs modules with stands with the
// firmware.
type mokState struct {
	Pending  bool `json:"pending,omitempty"`
	Enrolled bool `json:"enrolled,omitempty"`
}

// zpoolOf returns the pool a device belongs to. The caller holds m.mu.
func (m *Machine) zpoolOf(kernelPath string) *zpool {
	for _, p := range m.zpools {
		for _, v := range p.Vdevs {
			for _, d := range v.Devices {
				if d.Kernel == kernelPath {
					return p
				}
			}
		}
	}
	return nil
}

func (m *Machine) zpoolByName(name string, imported bool) *zpool {
	for _, p := range m.zpools {
		if p.Name == name && p.Imported == imported {
			return p
		}
	}
	return nil
}

// zfsReady reports why ZFS can't be used yet, if it can't. The caller
// holds m.mu.
func (m *Machine) zfsReady() error {
	if _, ok := m.packages["zfsutils-linux"]; !ok {
		return notFound("program /usr/sbin/zpool")
	}
	if !m.zfsCompiled(m.facts.Kernel) {
		return invalid("the ZFS modules are not loaded: none is compiled for the kernel %s", m.facts.Kernel)
	}
	if m.facts.Firmware.SecureBoot && (m.mok == nil || !m.mok.Enrolled) {
		return invalid("the ZFS modules are not loaded: Secure Boot refuses a module signed with a key the firmware doesn't trust")
	}
	return nil
}

type simZFS struct{ m *Machine }

func (z simZFS) Status(ctx context.Context) (system.ZFSStatus, error) {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return system.ZFSStatus{}, err
	}
	defer m.mu.Unlock()
	_, installed := m.packages["zfsutils-linux"]
	st := system.ZFSStatus{Installed: installed, SecureBoot: m.facts.Firmware.SecureBoot}
	if installed {
		st.Version = "2.3.2"
	}
	if m.mok != nil {
		st.KeyEnrolled, st.KeyPending = m.mok.Enrolled, m.mok.Pending
	}
	st.Loaded = installed && m.zfsReady() == nil
	st.Kernel, st.Kernels = m.facts.Kernel, m.zfsKernels()
	return st, nil
}

func (m *Machine) vdevSize(v zvdev) int64 {
	var smallest int64
	for _, d := range v.Devices {
		if s := m.deviceSize(d.Kernel); s > 0 && (smallest == 0 || s < smallest) {
			smallest = s
		}
	}
	n := int64(len(v.Devices))
	switch v.Type {
	case "mirror":
		return smallest
	case "raidz1":
		return (n - 1) * smallest
	case "raidz2":
		return (n - 2) * smallest
	case "raidz3":
		return (n - 3) * smallest
	}
	return smallest
}

func (m *Machine) zpoolView(p *zpool) system.ZPool {
	if !p.ScanEnds.IsZero() && !m.now().Before(p.ScanEnds) {
		p.Scan.State, p.Scan.Percent, p.Scan.Finished = "finished", 100, p.ScanEnds
		p.ScanEnds = time.Time{}
		for old := range p.ReplaceOld {
			m.dropZDev(p, old)
		}
		p.ReplaceOld = nil
	}
	v := system.ZPool{Name: p.Name, GUID: p.GUID, ReadOnly: p.ReadOnly, Scan: p.Scan, State: "ONLINE"}
	if p.Scan.State == "scanning" && !p.ScanEnds.IsZero() {
		if total := p.ScanEnds.Sub(p.ScanStart); total > 0 {
			v.Scan.Percent = min(99.9, 100*float64(m.now().Sub(p.ScanStart))/float64(total))
		}
	}
	if root := p.Datasets[p.Name]; root != nil {
		v.Mountpoint = root.Props["mountpoint"]
	}
	for _, vd := range p.Vdevs {
		out := system.ZVdev{Type: vd.Type, State: "ONLINE"}
		missing := 0
		for _, d := range vd.Devices {
			state := "ONLINE"
			if d.Missing {
				state = "UNAVAIL"
				missing++
			} else if dsk, _ := m.findDevice(d.Kernel); dsk != nil && m.health(dsk.Name).Failing {
				state = "DEGRADED"
			}
			out.Devices = append(out.Devices, system.ZDevice{Path: d.Path, State: state})
		}
		if missing > 0 || slices.ContainsFunc(out.Devices, func(d system.ZDevice) bool { return d.State != "ONLINE" }) {
			out.State = "DEGRADED"
			v.State = "DEGRADED"
		}
		v.Vdevs = append(v.Vdevs, out)
		v.SizeBytes += m.vdevSize(vd)
	}
	if mp := v.Mountpoint; mp != "" {
		v.AllocBytes = m.treeSize(mp)
	}
	v.FreeBytes = max(0, v.SizeBytes-v.AllocBytes)
	return v
}

func (m *Machine) dropZDev(p *zpool, kernel string) {
	for i := range p.Vdevs {
		p.Vdevs[i].Devices = slices.DeleteFunc(p.Vdevs[i].Devices, func(d zdev) bool { return d.Kernel == kernel })
		if len(p.Vdevs[i].Devices) == 1 && p.Vdevs[i].Type == "mirror" {
			p.Vdevs[i].Type = "disk"
		}
	}
	m.setDeviceFS(kernel, "", "", "")
}

func (z simZFS) Pools(ctx context.Context) ([]system.ZPool, error) { return z.list(ctx, true) }

func (z simZFS) Importable(ctx context.Context) ([]system.ZPool, error) { return z.list(ctx, false) }

func (z simZFS) list(ctx context.Context, imported bool) ([]system.ZPool, error) {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if err := m.zfsReady(); err != nil {
		return nil, err
	}
	out := []system.ZPool{}
	for _, p := range m.zpools {
		if p.Imported == imported {
			out = append(out, m.zpoolView(p))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (z simZFS) Create(ctx context.Context, spec system.ZPoolCreate) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "create", spec.Name); err != nil {
		return err
	}
	if err := m.zfsReady(); err != nil {
		return err
	}
	if m.zpoolByName(spec.Name, true) != nil {
		return fmt.Errorf("pool %s: %w", spec.Name, system.ErrExists)
	}
	p := &zpool{Name: spec.Name, Imported: true, Datasets: map[string]*zdataset{}, Snapshots: map[string]*zsnapshot{}}
	p.GUID = fmt.Sprintf("%d", hash(spec.Name+m.now().String())%1_000_000_000_000_000)
	for _, vs := range spec.Vdevs {
		vd := zvdev{Type: vs.Type}
		for _, dev := range vs.Devices {
			kernel, _, err := m.claimDevice(dev)
			if err != nil {
				return err
			}
			vd.Devices = append(vd.Devices, zdev{Path: dev, Kernel: kernel})
		}
		p.Vdevs = append(p.Vdevs, vd)
	}
	for _, vd := range p.Vdevs {
		for _, d := range vd.Devices {
			m.setDeviceFS(d.Kernel, "zfs_member", spec.Name, p.GUID)
		}
	}
	compression := spec.Compression
	if compression == "" {
		compression = "lz4"
	}
	p.Datasets[spec.Name] = &zdataset{Props: map[string]string{"mountpoint": spec.Mountpoint, "compression": compression}, Created: m.now()}
	m.zpools[p.GUID] = p
	return m.mountZPool(p)
}

// datasetMountpoint is where a dataset is mounted: its own mountpoint, or
// its parent's with its name below it. It is empty when ZFS mounts it
// nowhere, as one whose mountpoint is legacy.
func (p *zpool) datasetMountpoint(name string) string {
	ds := p.Datasets[name]
	if ds != nil && ds.Props["mountpoint"] != "" {
		if !path.IsAbs(ds.Props["mountpoint"]) {
			return ""
		}
		return ds.Props["mountpoint"]
	}
	parent := path.Dir(name)
	if parent == "." || parent == name {
		return ""
	}
	if mp := p.datasetMountpoint(parent); mp != "" {
		return mp + "/" + path.Base(name)
	}
	return ""
}

// mountZPool mounts a pool's datasets, parents first. The caller holds
// m.mu.
func (m *Machine) mountZPool(p *zpool) error {
	names := make([]string, 0, len(p.Datasets))
	for n := range p.Datasets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := m.mountDataset(p, n); err != nil {
			return err
		}
	}
	return nil
}

func (m *Machine) mountDataset(p *zpool, name string) error {
	mp := p.datasetMountpoint(name)
	if mp == "" || p.Datasets[name].Props["canmount"] == "off" {
		return nil
	}
	if _, ok := m.files[mp]; !ok {
		if err := m.mkdirParents(mp + "/x"); err != nil {
			return err
		}
	}
	for _, mt := range m.mounts {
		if mt.Target == mp {
			return nil
		}
	}
	opts := []string{"rw", "xattr", "noacl"}
	if p.ReadOnly {
		opts[0] = "ro"
	}
	m.mounts = append(m.mounts, system.Mount{Source: name, Target: mp, FSType: "zfs", Options: opts})
	return nil
}

func (m *Machine) unmountZPool(p *zpool) {
	m.mounts = slices.DeleteFunc(m.mounts, func(mt system.Mount) bool {
		return mt.FSType == "zfs" && (mt.Source == p.Name || strings.HasPrefix(mt.Source, p.Name+"/"))
	})
}

func (z simZFS) Import(ctx context.Context, name, mountpoint string, readOnly bool) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "import", name); err != nil {
		return err
	}
	if err := m.zfsReady(); err != nil {
		return err
	}
	if m.zpoolByName(name, true) != nil {
		return fmt.Errorf("pool %s: %w", name, system.ErrExists)
	}
	p := m.zpoolByName(name, false)
	if p == nil {
		return notFound("an importable pool called " + name)
	}
	p.Imported, p.ReadOnly = true, readOnly
	// zpool import -d /dev/disk/by-id names a device on an open encrypted
	// volume by a link of the volume's.
	for i := range p.Vdevs {
		for j, d := range p.Vdevs[i].Devices {
			if name, ok := strings.CutPrefix(d.Kernel, "/dev/mapper/"); ok && system.ValidCryptName(name) {
				p.Vdevs[i].Devices[j].Path = system.CryptByID(name)
			}
		}
	}
	if readOnly {
		return m.mountZPoolBelow(p, mountpoint)
	}
	if mountpoint != "" {
		p.Datasets[name].Props["mountpoint"] = mountpoint
	}
	return m.mountZPool(p)
}

func (z simZFS) Mount(ctx context.Context, name, mountpoint string, readOnly bool) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "mount", name); err != nil {
		return err
	}
	p := m.zpoolByName(name, true)
	if p == nil {
		return notFound("pool " + name)
	}
	m.mounts = slices.DeleteFunc(m.mounts, func(mt system.Mount) bool {
		return mt.FSType == "zfs" && (mt.Target == mountpoint || strings.HasPrefix(mt.Target, mountpoint+"/"))
	})
	if readOnly {
		return m.mountZPoolBelow(p, mountpoint)
	}
	p.Datasets[name].Props["mountpoint"] = mountpoint
	return m.mountZPool(p)
}

// mountZPoolBelow mounts the datasets of a pool taken in read-only, whose
// mount points can't change, below place as they are below the pool's own
// mount point, as the Linux backend does. The caller holds m.mu.
func (m *Machine) mountZPoolBelow(p *zpool, place string) error {
	root := p.datasetMountpoint(p.Name)
	if root == "" && p.Datasets[p.Name].Props["mountpoint"] == "" {
		root = "/" + p.Name
	}
	names := make([]string, 0, len(p.Datasets))
	for n := range p.Datasets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		mp := p.datasetMountpoint(n)
		if n == p.Name {
			mp = root
		} else if mp == "" && root != "" && p.Datasets[n].Props["mountpoint"] == "" {
			mp = root + strings.TrimPrefix(n, p.Name)
		}
		if mp == "" || !path.IsAbs(mp) || p.Datasets[n].Props["canmount"] == "off" {
			continue
		}
		rel := mp
		if root != "/" && (rel == root || strings.HasPrefix(rel, root+"/")) {
			rel = strings.TrimPrefix(rel, root)
		}
		target := path.Join(place, rel)
		if target != place && !strings.HasPrefix(target, place+"/") {
			continue
		}
		if _, ok := m.files[target]; !ok {
			if err := m.mkdirParents(target + "/x"); err != nil {
				return err
			}
		}
		if !slices.ContainsFunc(m.mounts, func(mt system.Mount) bool { return mt.Target == target }) {
			m.mounts = append(m.mounts, system.Mount{Source: n, Target: target, FSType: "zfs", Options: []string{"ro", "xattr", "noacl"}})
		}
	}
	return nil
}

func (z simZFS) Export(ctx context.Context, name string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "export", name); err != nil {
		return err
	}
	p, err := m.importedPool(name, false)
	if err != nil {
		return err
	}
	for _, mt := range m.secondMounts() {
		if dataset, _, _ := strings.Cut(mt.Source, "/"); mt.FSType == "zfs" && dataset == name {
			return invalid("cannot export '%s': pool is busy", name)
		}
	}
	m.unmountZPool(p)
	p.Imported = false
	return nil
}

// importedPool returns an imported pool, refusing a read-only one when
// writable is set. The caller holds m.mu.
func (m *Machine) importedPool(name string, writable bool) (*zpool, error) {
	if err := m.zfsReady(); err != nil {
		return nil, err
	}
	p := m.zpoolByName(name, true)
	if p == nil {
		return nil, notFound("pool " + name)
	}
	if writable && p.ReadOnly {
		return nil, invalid("pool %s is imported read-only", name)
	}
	m.zpoolView(p)
	return p, nil
}

func (z simZFS) AddVdev(ctx context.Context, pool string, spec system.ZVdevSpec) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "add", pool); err != nil {
		return err
	}
	p, err := m.importedPool(pool, true)
	if err != nil {
		return err
	}
	vd := zvdev{Type: spec.Type}
	for _, dev := range spec.Devices {
		kernel, _, err := m.claimDevice(dev)
		if err != nil {
			return err
		}
		vd.Devices = append(vd.Devices, zdev{Path: dev, Kernel: kernel})
	}
	for _, d := range vd.Devices {
		m.setDeviceFS(d.Kernel, "zfs_member", p.Name, p.GUID)
	}
	p.Vdevs = append(p.Vdevs, vd)
	return nil
}

// findZDev finds a device of a pool by how the pool names it or by its
// kernel path.
func (m *Machine) findZDev(p *zpool, dev string) (int, int) {
	kernel, _, _ := m.kernelPath(dev)
	for i, v := range p.Vdevs {
		for j, d := range v.Devices {
			if d.Path == dev || d.Kernel == dev || (kernel != "" && d.Kernel == kernel) {
				return i, j
			}
		}
	}
	return -1, -1
}

func (m *Machine) startScan(p *zpool, function string) {
	size := m.zpoolView(p).AllocBytes
	p.Scan = system.ZPoolScan{Function: function, State: "scanning"}
	p.ScanStart = m.now()
	p.ScanEnds = p.ScanStart.Add(syncDuration(max(size, 1e12)))
}

func (z simZFS) Attach(ctx context.Context, pool, existing, device string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "attach", pool+" "+device); err != nil {
		return err
	}
	p, err := m.importedPool(pool, true)
	if err != nil {
		return err
	}
	i, _ := m.findZDev(p, existing)
	if group, index, ok := strings.Cut(existing, "-"); ok && i < 0 {
		// A group named as zpool names it, such as raidz1-0, widens.
		n := -1
		fmt.Sscan(index, &n)
		if n >= 0 && n < len(p.Vdevs) && p.Vdevs[n].Type == group {
			i = n
		}
	}
	if i < 0 {
		return notFound(existing + " in pool " + pool)
	}
	kernel, _, err := m.claimDevice(device)
	if err != nil {
		return err
	}
	m.setDeviceFS(kernel, "zfs_member", p.Name, p.GUID)
	if p.Vdevs[i].Type == "disk" {
		p.Vdevs[i].Type = "mirror"
	}
	p.Vdevs[i].Devices = append(p.Vdevs[i].Devices, zdev{Path: device, Kernel: kernel})
	m.startScan(p, "resilver")
	return nil
}

func (z simZFS) Replace(ctx context.Context, pool, old, device string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "replace", pool+" "+old+" "+device); err != nil {
		return err
	}
	p, err := m.importedPool(pool, true)
	if err != nil {
		return err
	}
	i, j := m.findZDev(p, old)
	if i < 0 {
		return notFound(old + " in pool " + pool)
	}
	kernel, _, err := m.claimDevice(device)
	if err != nil {
		return err
	}
	m.setDeviceFS(kernel, "zfs_member", p.Name, p.GUID)
	oldKernel := p.Vdevs[i].Devices[j].Kernel
	p.Vdevs[i].Devices[j] = zdev{Path: device, Kernel: kernel}
	if !slices.ContainsFunc(m.disks, func(d *system.Disk) bool { return d.Path == oldKernel }) {
		oldKernel = ""
	}
	if oldKernel != "" {
		m.setDeviceFS(oldKernel, "", "", "")
	}
	m.startScan(p, "resilver")
	return nil
}

func (z simZFS) Scrub(ctx context.Context, pool string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "scrub", pool); err != nil {
		return err
	}
	p, err := m.importedPool(pool, false)
	if err != nil {
		return err
	}
	if p.Scan.State == "scanning" {
		return invalid("pool %s is busy with a %s", pool, p.Scan.Function)
	}
	m.startScan(p, "scrub")
	return nil
}

// dataset returns a dataset of an imported pool. The caller holds m.mu.
func (m *Machine) dataset(name string, writable bool) (*zpool, *zdataset, error) {
	poolName, _, _ := strings.Cut(name, "/")
	p, err := m.importedPool(poolName, writable)
	if err != nil {
		return nil, nil, err
	}
	ds, ok := p.Datasets[name]
	if !ok {
		return nil, nil, notFound("dataset " + name)
	}
	return p, ds, nil
}

func (z simZFS) Datasets(ctx context.Context, pool string) ([]system.ZDataset, error) {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	p, err := m.importedPool(pool, false)
	if err != nil {
		return nil, err
	}
	free := m.zpoolView(p).FreeBytes
	out := []system.ZDataset{}
	for name, ds := range p.Datasets {
		mp := p.datasetMountpoint(name)
		used := int64(0)
		if mp != "" {
			used = m.treeSize(mp)
		}
		v := system.ZDataset{Name: name, Mountpoint: mp, UsedBytes: used, AvailBytes: free, Compression: ds.Props["compression"]}
		if q := ds.Props["quota"]; q != "" && q != "none" {
			fmt.Sscan(q, &v.QuotaBytes)
			v.AvailBytes = max(0, min(free, v.QuotaBytes-used))
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (z simZFS) CreateDataset(ctx context.Context, name string, props map[string]string) error {
	if !system.ValidZDataset(name) || !strings.Contains(name, "/") {
		return invalid("dataset name %q", name)
	}
	if err := system.CheckZFSProperties(props); err != nil {
		return err
	}
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "create_dataset", name); err != nil {
		return err
	}
	p, _, err := m.dataset(path.Dir(name), true)
	if err != nil {
		return err
	}
	if _, ok := p.Datasets[name]; ok {
		return fmt.Errorf("dataset %s: %w", name, system.ErrExists)
	}
	p.Datasets[name] = &zdataset{Props: cloneProps(props), Created: m.now()}
	return m.mountDataset(p, name)
}

func cloneProps(props map[string]string) map[string]string {
	out := make(map[string]string, len(props))
	for k, v := range props {
		out[k] = v
	}
	return out
}

func (z simZFS) SetProperties(ctx context.Context, name string, props map[string]string) error {
	if err := system.CheckZFSProperties(props); err != nil {
		return err
	}
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "set", name); err != nil {
		return err
	}
	_, ds, err := m.dataset(name, true)
	if err != nil {
		return err
	}
	for k, v := range props {
		ds.Props[k] = v
	}
	return nil
}

func (z simZFS) Properties(ctx context.Context, name string) (map[string]string, error) {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	p, _, err := m.dataset(name, false)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, key := range system.ZFSProperties() {
		// Unset properties come from the parent, as ZFS inherits them.
		v := ""
		for n := name; ; n = path.Dir(n) {
			if d, ok := p.Datasets[n]; ok && d.Props[key] != "" {
				v = d.Props[key]
				break
			}
			if !strings.Contains(n, "/") {
				break
			}
		}
		if key == "mountpoint" {
			v = p.datasetMountpoint(name)
		}
		out[key] = system.NormalizeZFSValue(key, v)
	}
	return out, nil
}

func (z simZFS) DestroyDataset(ctx context.Context, name string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "destroy", name); err != nil {
		return err
	}
	if !strings.Contains(name, "/") {
		return invalid("a pool's top dataset goes with the pool")
	}
	p, _, err := m.dataset(name, true)
	if err != nil {
		return err
	}
	for other := range p.Datasets {
		if strings.HasPrefix(other, name+"/") {
			return fmt.Errorf("dataset %s has the dataset %s: %w", name, other, system.ErrNotEmpty)
		}
	}
	for key, s := range p.Snapshots {
		if s.Dataset == name {
			delete(p.Snapshots, key)
		}
	}
	mp := p.datasetMountpoint(name)
	delete(p.Datasets, name)
	if mp != "" {
		m.mounts = slices.DeleteFunc(m.mounts, func(mt system.Mount) bool { return mt.Target == mp && mt.FSType == "zfs" })
		m.removeTree(mp)
	}
	return nil
}

func (z simZFS) Snapshots(ctx context.Context, dataset string) ([]system.ZSnapshot, error) {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	p, _, err := m.dataset(dataset, false)
	if err != nil {
		return nil, err
	}
	out := []system.ZSnapshot{}
	for _, s := range p.Snapshots {
		if s.Dataset != dataset {
			continue
		}
		var size int64
		for _, f := range s.Files {
			size += int64(len(f.Data))
		}
		out = append(out, system.ZSnapshot{Name: s.Name, Created: s.Created, UsedBytes: size / 10})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Created.Before(out[j].Created) || out[i].Created.Equal(out[j].Created) && out[i].Name < out[j].Name
	})
	return out, nil
}

func (z simZFS) Snapshot(ctx context.Context, dataset, snapshot string) error {
	if !system.ValidZSnapshot(snapshot) {
		return invalid("snapshot name %q", snapshot)
	}
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "snapshot", dataset+"@"+snapshot); err != nil {
		return err
	}
	p, _, err := m.dataset(dataset, true)
	if err != nil {
		return err
	}
	key := dataset + "@" + snapshot
	if _, ok := p.Snapshots[key]; ok {
		return fmt.Errorf("snapshot %s: %w", key, system.ErrExists)
	}
	s := &zsnapshot{Dataset: dataset, Name: snapshot, Created: m.now(), Files: map[string]fileJSON{}}
	if mp := p.datasetMountpoint(dataset); mp != "" {
		for fp, n := range m.files {
			if isUnder(fp, mp) && fp != mp {
				s.Files[strings.TrimPrefix(fp, mp)] = fileJSON{Mode: n.mode, UID: n.uid, GID: n.gid, Data: n.data, Target: n.target, ModTime: n.modTime, Touched: n.touched}
			}
		}
	}
	if p.Snapshots == nil {
		p.Snapshots = map[string]*zsnapshot{}
	}
	p.Snapshots[key] = s
	return nil
}

func (z simZFS) Rollback(ctx context.Context, dataset, snapshot string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "rollback", dataset+"@"+snapshot); err != nil {
		return err
	}
	p, _, err := m.dataset(dataset, true)
	if err != nil {
		return err
	}
	s, ok := p.Snapshots[dataset+"@"+snapshot]
	if !ok {
		return notFound("snapshot " + dataset + "@" + snapshot)
	}
	for key, other := range p.Snapshots {
		if other.Dataset == dataset && other.Created.After(s.Created) {
			delete(p.Snapshots, key)
		}
	}
	mp := p.datasetMountpoint(dataset)
	if mp == "" {
		return nil
	}
	for fp := range m.files {
		if isUnder(fp, mp) && fp != mp {
			delete(m.files, fp)
		}
	}
	for rel, f := range s.Files {
		m.files[mp+rel] = &node{mode: f.Mode, uid: f.UID, gid: f.GID, data: f.Data, target: f.Target, modTime: f.ModTime, touched: f.Touched}
	}
	return nil
}

func (z simZFS) DestroySnapshot(ctx context.Context, dataset, snapshot string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "destroy_snapshot", dataset+"@"+snapshot); err != nil {
		return err
	}
	p, _, err := m.dataset(dataset, true)
	if err != nil {
		return err
	}
	key := dataset + "@" + snapshot
	if _, ok := p.Snapshots[key]; !ok {
		return notFound("snapshot " + key)
	}
	delete(p.Snapshots, key)
	return nil
}

func (z simZFS) EnrollKey(ctx context.Context, password string) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "enroll_key", ""); err != nil {
		return err
	}
	if !m.facts.Firmware.SecureBoot {
		return invalid("Secure Boot is off, so no key needs enrolling")
	}
	if _, ok := m.packages[system.ZFSModulePackage]; !ok && m.files["/var/lib/dkms/mok.pub"] == nil {
		return notFound("the key DKMS signs modules with, which installing ZFS makes")
	}
	if len(password) < 8 || len(password) > 256 {
		return invalid("the one-time password must be between 8 and 256 characters")
	}
	if m.mok == nil {
		m.mok = &mokState{}
	}
	if !m.mok.Enrolled {
		m.mok.Pending = true
	}
	return nil
}

// burnIn is a surface test of a disk.
type burnIn struct {
	Started  time.Time     `json:"started"`
	Duration time.Duration `json:"duration"`
	Passes   int           `json:"passes"`
	Stopped  time.Time     `json:"stopped,omitzero"`
}

type simTasks struct{ m *Machine }

func (c simTasks) Queue(ctx context.Context, unit string) error {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	if err := m.record("units", "queue", unit); err != nil {
		m.mu.Unlock()
		return err
	}
	wasActive := m.unitState(unit).Active()
	err := m.startUnit(unit)
	var run []system.Command
	if err == nil && !wasActive {
		run = m.oneshotProgram(unit)
	}
	m.mu.Unlock()
	if run != nil {
		m.runUnitProgram(ctx, unit, run)
	}
	return err
}

// burnInDuration is how long the simulator's burn-in of a disk takes: two
// minutes a terabyte for every pass, so it ends in a sitting.
func burnInDuration(size int64, passes int) time.Duration {
	return max(30*time.Second, time.Duration(size/1e12)*2*time.Minute*time.Duration(passes))
}

func (c simTasks) StartBurnIn(ctx context.Context, name string, spec system.BurnInSpec) error {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("disks", "burn_in", name); err != nil {
		return err
	}
	d, p := m.findDevice(name)
	if d == nil || p != nil || slices.Contains(m.arrayDevices(), d) {
		return notFound("disk " + name)
	}
	if spec.Passes < 1 || spec.Passes > 4 {
		return invalid("burn-in passes %d", spec.Passes)
	}
	if err := m.deviceFree(d.Path); err != nil {
		return err
	}
	for _, part := range d.Partitions {
		if err := m.deviceFree(part.Path); err != nil {
			return err
		}
	}
	h := m.health(d.Name)
	if h.BurnIn != nil && h.BurnIn.Stopped.IsZero() && m.now().Before(h.BurnIn.Started.Add(h.BurnIn.Duration)) {
		return invalid("a burn-in is already running on %s", d.Name)
	}
	// Writing the patterns overwrites everything on the disk.
	d.FSType, d.Label, d.UUID, d.Partitions = "", "", "", nil
	h.BurnIn = &burnIn{Started: m.now(), Duration: burnInDuration(d.SizeBytes, spec.Passes), Passes: spec.Passes}
	h.Standby = false
	return nil
}

func (c simTasks) BurnIn(ctx context.Context, name string) (system.BurnInState, error) {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return system.BurnInState{}, err
	}
	defer m.mu.Unlock()
	d, p := m.findDevice(name)
	if d == nil || p != nil {
		return system.BurnInState{}, notFound("disk " + name)
	}
	h := m.health(d.Name)
	b := h.BurnIn
	if b == nil {
		return system.BurnInState{State: "idle"}, nil
	}
	st := system.BurnInState{Started: b.Started}
	elapsed := m.now().Sub(b.Started)
	if !b.Stopped.IsZero() {
		elapsed = b.Stopped.Sub(b.Started)
	}
	frac := min(1, float64(elapsed)/float64(b.Duration))
	st.Percent = 100 * frac
	steps := float64(b.Passes * system.BurnInPatterns)
	step := min(int(frac*steps), int(steps)-1)
	st.Pass, st.Pattern = step/system.BurnInPatterns+1, step%system.BurnInPatterns+1
	if h.Failing {
		st.BadBlocks = int64(frac * float64(h.Reallocated+h.Pending) * 16)
	}
	switch {
	case !b.Stopped.IsZero():
		st.State, st.Finished = "stopped", b.Stopped
	case frac < 1:
		st.State = "running"
	case st.BadBlocks > 0:
		st.State, st.Finished = "failed", b.Started.Add(b.Duration)
	default:
		st.State, st.Finished = "passed", b.Started.Add(b.Duration)
	}
	return st, nil
}

func (c simTasks) StopBurnIn(ctx context.Context, name string) error {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("disks", "stop_burn_in", name); err != nil {
		return err
	}
	d, p := m.findDevice(name)
	if d == nil || p != nil {
		return notFound("disk " + name)
	}
	if b := m.health(d.Name).BurnIn; b != nil && b.Stopped.IsZero() && m.now().Before(b.Started.Add(b.Duration)) {
		b.Stopped = m.now()
	}
	return nil
}

func (c simTasks) SpinDown(ctx context.Context, name string) error {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("disks", "spin_down", name); err != nil {
		return err
	}
	d, p := m.findDevice(name)
	if d == nil || p != nil {
		return notFound("disk " + name)
	}
	if !d.Rotational {
		return invalid("%s doesn't spin", d.Name)
	}
	m.health(d.Name).Standby = true
	return nil
}

func (c simTasks) PowerState(ctx context.Context, name string) (string, error) {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return "", err
	}
	defer m.mu.Unlock()
	d, p := m.findDevice(name)
	if d == nil || p != nil {
		return "", notFound("disk " + name)
	}
	if m.health(d.Name).Standby {
		return system.PowerStandby, nil
	}
	return system.PowerActive, nil
}

// AddDisk puts a disk in the simulated server, as plugging one in does.
// A disk may come with partitions and filesystems, as one moved in from
// another server does. Two may have one serial, as in some USB docks, when
// their links under /dev/disk/by-id tell them apart.
func (m *Machine) AddDisk(d system.Disk) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d.Name == "" || d.SizeBytes <= 0 || d.Serial == "" {
		return invalid("a disk needs a name, a serial and a size")
	}
	if d.Path == "" {
		d.Path = "/dev/" + d.Name
	}
	if d.ByID == "" {
		bus := "ata"
		if d.Transport == "nvme" {
			bus = "nvme"
		}
		d.ByID = system.DiskByIDDir + "/" + bus + "-" + strings.ReplaceAll(d.Model, " ", "_") + "_" + d.Serial
	}
	for _, other := range m.disks {
		if other.Name == d.Name || other.ByID == d.ByID {
			return fmt.Errorf("disk %s: %w", d.Name, system.ErrExists)
		}
	}
	if d.Transport == "" {
		d.Transport = "sata"
	}
	d.System, d.MountPoints, d.Holders = false, nil, nil
	for i := range d.Partitions {
		pt := &d.Partitions[i]
		if pt.Name == "" {
			pt.Name = fmt.Sprintf("%s%d", d.Name, pt.Number)
		}
		if pt.Path == "" {
			pt.Path = "/dev/" + pt.Name
		}
		pt.MountPoints, pt.Holders = nil, nil
	}
	disk := d
	m.disks = append(m.disks, &disk)
	// Disks that carried an array or a pool bring its superblocks along.
	m.changed()
	return nil
}

// AddDisc puts a disc in an optical drive of the simulated server, such as
// the CD image a virtual machine is given. Optical lists it with the
// filesystem it holds and it can be mounted, but as on Linux, List leaves
// it out and no disk operation reaches it.
func (m *Machine) AddDisc(d system.Disk) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d.Name == "" {
		return invalid("a disc needs the name of its drive")
	}
	if d.Path == "" {
		d.Path = "/dev/" + d.Name
	}
	if other, _ := m.findDevice(d.Path); other != nil || m.findDisc(d.Path) != nil {
		return fmt.Errorf("drive %s: %w", d.Name, system.ErrExists)
	}
	if d.ByID == "" && d.Serial != "" {
		d.ByID = system.DiskByIDDir + "/ata-" + strings.ReplaceAll(d.Model, " ", "_") + "_" + d.Serial
	}
	d.Removable, d.System, d.MountPoints, d.Partitions, d.Holders = true, false, nil, nil, nil
	disc := d
	m.discs = append(m.discs, &disc)
	m.changed()
	return nil
}

// findDisc finds the disc in an optical drive by the drive's kernel name,
// path or link. The caller holds m.mu.
func (m *Machine) findDisc(dev string) *system.Disk {
	name := strings.TrimPrefix(dev, "/dev/")
	for _, d := range m.discs {
		if d.Name == name || d.Path == dev || (d.ByID != "" && d.ByID == dev) {
			return d
		}
	}
	return nil
}

// AddForeignArray puts the superblocks of an array made on another server
// on disks of this one, as moving its disks in does. The disks must be in
// the server already.
func (m *Machine) AddForeignArray(spec system.MDCreate, fsType string) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a := &mdArray{Name: spec.Name, UUID: spec.UUID, Level: spec.Level, RaidDevices: len(spec.Devices), HomeHost: "elsewhere"}
	var smallest int64
	for i, dev := range spec.Devices {
		kernel, size, err := m.claimDevice(dev)
		if err != nil {
			return err
		}
		smallest = min(smallest, size)
		if smallest == 0 {
			smallest = size
		}
		a.Members = append(a.Members, mdMember{Device: kernel, Slot: i, State: "active"})
		m.setDeviceFS(kernel, "linux_raid_member", "elsewhere:"+spec.Name, dashedUUID(spec.UUID))
	}
	a.Dev = &system.Disk{SizeBytes: arraySize(spec.Level, len(spec.Devices), smallest), Transport: "md", ByID: system.MDByID(spec.UUID),
		FSType: fsType, UUID: m.fsUUID(spec.UUID, fsType, spec.Name)}
	m.arrays[spec.UUID] = a
	m.changed()
	return nil
}

// AddForeignZPool puts a ZFS pool made on another server, such as one of
// Unraid or TrueNAS, on disks of this one, exported, as moving its disks in
// does. This server needs no ZFS for it. The disks must be in the server
// already.
func (m *Machine) AddForeignZPool(spec system.ZPoolCreate) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := &zpool{Name: spec.Name, Datasets: map[string]*zdataset{}, Snapshots: map[string]*zsnapshot{}}
	p.GUID = fmt.Sprintf("%d", hash("elsewhere:"+spec.Name)%1_000_000_000_000_000)
	for _, vs := range spec.Vdevs {
		vd := zvdev{Type: vs.Type}
		for _, dev := range vs.Devices {
			kernel, _, err := m.claimDevice(dev)
			if err != nil {
				return err
			}
			vd.Devices = append(vd.Devices, zdev{Path: dev, Kernel: kernel})
			m.setDeviceFS(kernel, "zfs_member", spec.Name, p.GUID)
		}
		p.Vdevs = append(p.Vdevs, vd)
	}
	p.Datasets[spec.Name] = &zdataset{Props: map[string]string{"mountpoint": spec.Mountpoint, "compression": cmp.Or(spec.Compression, "lz4")}, Created: m.now()}
	m.zpools[p.GUID] = p
	m.changed()
	return nil
}

// RemoveDisk takes a disk out of the server, as pulling it does: arrays and
// pools it was in run without it.
func (m *Machine) RemoveDisk(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.disks, func(d *system.Disk) bool { return d.Name == name })
	if i < 0 {
		return notFound("disk " + name)
	}
	d := m.disks[i]
	if d.System {
		return invalid("%s holds the running system", name)
	}
	paths := []string{d.Path}
	for _, p := range d.Partitions {
		paths = append(paths, p.Path)
		m.forgetSpare(p.Path)
	}
	// An encrypted volume on the disk goes with it.
	for cname, v := range m.crypts {
		if slices.Contains(paths, v.Device) {
			paths = append(paths, v.Volume.Path)
			delete(m.crypts, cname)
		}
	}
	for _, a := range m.arrays {
		for j := range a.Members {
			if slices.Contains(paths, a.Members[j].Device) {
				a.Members[j].Missing, a.Members[j].State = true, "faulty"
			}
		}
	}
	for _, p := range m.zpools {
		for vi := range p.Vdevs {
			for di := range p.Vdevs[vi].Devices {
				if slices.Contains(paths, p.Vdevs[vi].Devices[di].Kernel) {
					p.Vdevs[vi].Devices[di].Missing = true
				}
			}
		}
	}
	// A Btrfs filesystem runs on without the device, and stays mounted
	// from another of its own.
	keys := make([]string, 0, len(m.btrfsFS))
	for key := range m.btrfsFS {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		fsys := m.btrfsFS[key]
		var kept []string
		for _, dev := range fsys.devices {
			if slices.Contains(paths, dev) {
				fsys.missing = append(fsys.missing, btrfsMissing{Path: dev, SizeBytes: m.deviceSize(dev)})
			} else {
				kept = append(kept, dev)
			}
		}
		if len(kept) < len(fsys.devices) {
			fsys.devices = kept
			m.rekeyBtrfs(fsys, paths)
		}
	}
	var gone []string
	m.mounts = slices.DeleteFunc(m.mounts, func(mt system.Mount) bool {
		if slices.Contains(paths, mt.Source) {
			gone = append(gone, mt.Target)
			return true
		}
		return false
	})
	// systemd stops a mount unit once its device goes, so starting the
	// unit again mounts the disk that takes the device's place.
	var units []string
	for name, rt := range m.units {
		if path.Ext(name) != ".mount" || rt.active != "active" {
			continue
		}
		if content, _ := m.unitFile(name); slices.Contains(gone, unitDirective(content, "Where")) {
			units = append(units, name)
		}
	}
	slices.Sort(units)
	for _, name := range units {
		m.stopUnit(name)
	}
	m.disks = slices.Delete(m.disks, i, i+1)
	m.changed()
	return nil
}

// writable refuses changes below a filesystem mounted read-only, as the
// kernel does. The caller holds m.mu.
func (m *Machine) writable(p string) error {
	if mt, ok := m.mountOf(p); ok && mt.Target != p && slices.Contains(mt.Options, "ro") {
		return fmt.Errorf("%s is on %s, which is mounted read-only: %w", p, mt.Target, system.ErrInvalid)
	}
	return nil
}

// mountFromUnit mounts what a mount unit describes, as systemd does when it
// starts the unit, making the mount point when it is missing. The caller
// holds m.mu.
func (m *Machine) mountFromUnit(name string) error {
	content, _ := m.unitFile(name)
	what, where, fstype := unitDirective(content, "What"), unitDirective(content, "Where"), unitDirective(content, "Type")
	if what == "" || where == "" || fstype == "" {
		return invalid("mount unit %s names no device, mount point or type", name)
	}
	for _, mt := range m.mounts {
		if mt.Target == where {
			return nil
		}
	}
	if _, ok := m.files[where]; !ok {
		if err := m.mkdirParents(where + "/x"); err != nil {
			return err
		}
	}
	mt := system.Mount{Source: what, Target: where, FSType: fstype, Options: strings.Split(unitDirective(content, "Options"), ",")}
	switch {
	case strings.HasPrefix(what, "/dev/"):
		d, p := m.findDevice(what)
		if d == nil {
			return notFound("device " + what)
		}
		got, kernel := d.FSType, d.Path
		if p != nil {
			got, kernel = p.FSType, p.Path
		}
		if got != fstype {
			return invalid("%s holds %q, not %s", what, got, fstype)
		}
		if fstype == "btrfs" {
			if err := m.btrfsMountable(what, kernel, mt.Options); err != nil {
				return err
			}
		}
		if v := m.volumeOf(kernel); v != nil && v.ReadOnly && !slices.Contains(mt.Options, "ro") {
			return invalid("%s is write-protected, opened read-only", what)
		}
		if err := m.mountDevice(what, kernel, fstype, mt.Options); err != nil {
			return err
		}
		mt.Source = kernel
		// A filesystem stays read-only for as long as anything has it so:
		// mount warns that it mounts it read-only after all, and succeeds.
		if !slices.Contains(mt.Options, "ro") && m.pinnedReadOnly(kernel) {
			mt.Options = append([]string{"ro"}, mt.Options...)
		}
	case fstype == "fuse.mergerfs":
		for _, branch := range strings.Split(what, ":") {
			dir, _, _ := strings.Cut(branch, "=")
			if n, ok := m.files[dir]; !ok || !n.mode.IsDir() {
				return notFound("union directory " + dir)
			}
		}
	default:
		return invalid("mount unit %s mounts %s, which the simulator doesn't know", name, what)
	}
	m.mounts = append(m.mounts, mt)
	return nil
}

// unmountUnit unmounts what a mount unit mounted. The caller holds m.mu.
func (m *Machine) unmountUnit(name string) {
	content, _ := m.unitFile(name)
	where := unitDirective(content, "Where")
	m.mounts = slices.DeleteFunc(m.mounts, func(mt system.Mount) bool { return mt.Target == where })
}
