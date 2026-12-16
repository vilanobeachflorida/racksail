package sim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// virtState is what the simulated Incus keeps: its storage pools, its
// instances with their disks and snapshots, and the images it downloaded.
type virtState struct {
	Listen    string                  `json:"listen,omitempty"`
	Pools     map[string]*simPool     `json:"pools"`
	Instances map[string]*simInstance `json:"instances"`
	Images    map[string]bool         `json:"images,omitempty"`
}

type simPool struct {
	Driver string `json:"driver"`
	Source string `json:"source"`
}

type simInstance struct {
	Spec      system.InstanceSpec        `json:"spec"`
	State     string                     `json:"state"`
	CreatedAt time.Time                  `json:"createdAt"`
	StartedAt time.Time                  `json:"startedAt,omitzero"`
	CPUBase   float64                    `json:"cpuBase,omitempty"`
	Snapshots []simSnapshot              `json:"snapshots,omitempty"`
	Disks     map[string]*simDisk        `json:"disks"`
	Console   []byte                     `json:"console,omitempty"`
	Guest     *system.InstanceGuestAgent `json:"guest,omitempty"`
}

type simSnapshot struct {
	system.InstanceSnapshot
	Spec  system.InstanceSpec `json:"spec"`
	Disks map[string]*simDisk `json:"disks"`
}

// simDisk is a disk of a simulated instance: its size and, for disks
// written from an image, what the image held.
type simDisk struct {
	SizeBytes int64  `json:"sizeBytes"`
	Data      []byte `json:"data,omitempty"`
}

func (d *simDisk) clone() *simDisk {
	return &simDisk{SizeBytes: d.SizeBytes, Data: slices.Clone(d.Data)}
}

// simIncusVersion is the version of Incus Debian 13 ships.
const simIncusVersion = "6.0.4"

// The certificate the simulated Incus answers other servers with.
const simIncusCertificate = "-----BEGIN CERTIFICATE-----\nMIIBszCCATigAwIBAgIQc2ltdWxhdGVkIGluY3VzMAoGCCqGSM49BAMDMBAxDjAM\nBgNVBAMMBWluY3VzMB4XDTI2MDEwMTAwMDAwMFoXDTM2MDEwMTAwMDAwMFowEDEO\nMAwGA1UEAwwFaW5jdXMwdjAQBgcqhkjOPQIBBgUrgQQAIgNiAAQ=\n-----END CERTIFICATE-----\n"

type simVirt struct{ m *Machine }

// virt returns the machine's Incus state, making it the first time. The
// caller holds m.mu.
func (m *Machine) virtLocked() *virtState {
	if m.virt == nil {
		m.virt = &virtState{Pools: map[string]*simPool{}, Instances: map[string]*simInstance{}, Images: map[string]bool{}}
	}
	return m.virt
}

// bootInstances does what Incus does as the server boots: every instance
// stopped with it, and those with boot.autostart start, in their order,
// highest priority first, when Incus starts at boot, as its daemon or
// incus-startup does once enabled. The caller holds m.mu.
func (m *Machine) bootInstances(now time.Time) {
	if m.virt == nil {
		return
	}
	starts := m.enabled["incus.service"] || m.enabled["incus-startup.service"]
	names := slices.Sorted(maps.Keys(m.virt.Instances))
	priority := func(name string) int {
		p, _ := strconv.Atoi(m.virt.Instances[name].Spec.Config["boot.autostart.priority"])
		return p
	}
	slices.SortStableFunc(names, func(a, b string) int { return priority(b) - priority(a) })
	for _, name := range names {
		in := m.virt.Instances[name]
		in.State, in.StartedAt = system.StateStopped, time.Time{}
		if starts && in.Spec.Config["boot.autostart"] == "true" {
			in.State, in.StartedAt = system.StateRunning, now
			m.logLocked("incus.service", "incusd", 0, 6, "Started instance "+name+" as the server booted")
		}
	}
}

// incusReady says why the simulated Incus can't answer, as a real server
// says when it isn't installed or isn't running. The caller holds m.mu.
func (m *Machine) incusReady() error {
	if _, ok := m.packages["incus"]; !ok {
		return fmt.Errorf("incus isn't installed: %w", system.ErrNotFound)
	}
	if st := m.unitState("incus.service"); st.ActiveState != "active" {
		if sock := m.unitState("incus.socket"); sock.ActiveState != "active" {
			return fmt.Errorf("incus isn't running: %w", system.ErrInvalid)
		}
	}
	return nil
}

// lockVirt takes the machine's lock once Incus answers, recording the call.
func (v simVirt) lockVirt(ctx context.Context, op, target string) (*virtState, error) {
	m := v.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	if err := m.record("virt", op, target); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if err := m.incusReady(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	return m.virtLocked(), nil
}

func (v simVirt) Status(ctx context.Context) (system.VirtStatus, error) {
	st, err := v.lockVirt(ctx, "status", "")
	if err != nil {
		return system.VirtStatus{}, err
	}
	defer v.m.mu.Unlock()
	out := system.VirtStatus{Version: simIncusVersion, Listen: st.Listen}
	if st.Listen != "" {
		out.Certificate = simIncusCertificate
	}
	for _, name := range slices.Sorted(maps.Keys(st.Pools)) {
		p := st.Pools[name]
		out.Pools = append(out.Pools, system.VirtPool{Name: name, Driver: p.Driver, Source: p.Source, UsedBy: st.poolUse(name)})
	}
	return out, nil
}

// poolUse counts the instances and volumes in a pool.
func (st *virtState) poolUse(name string) int {
	n := 0
	for _, in := range st.Instances {
		if in.Spec.Pool == name {
			n += 1 + len(in.Spec.Volumes)
		}
	}
	return n
}

func (v simVirt) EnsurePool(ctx context.Context, pool system.VirtPool) (bool, error) {
	st, err := v.lockVirt(ctx, "ensure_pool", pool.Name)
	if err != nil {
		return false, err
	}
	m := v.m
	defer m.mu.Unlock()
	if p, ok := st.Pools[pool.Name]; ok {
		if p.Source != pool.Source {
			return false, fmt.Errorf("the storage pool %s keeps its disks in %s, not %s: %w", pool.Name, p.Source, pool.Source, system.ErrExists)
		}
		return false, nil
	}
	n, ok := m.files[pool.Source]
	if !ok || !n.mode.IsDir() {
		return false, notFound("directory " + pool.Source)
	}
	driver := pool.Driver
	if driver == "" {
		driver = "dir"
		if m.subvolumeFS(pool.Source) != "" {
			driver = "btrfs"
		}
	}
	st.Pools[pool.Name] = &simPool{Driver: driver, Source: pool.Source}
	return true, nil
}

func (v simVirt) DeletePool(ctx context.Context, name string) (bool, error) {
	st, err := v.lockVirt(ctx, "delete_pool", name)
	if err != nil {
		return false, err
	}
	defer v.m.mu.Unlock()
	if _, ok := st.Pools[name]; !ok {
		return false, nil
	}
	if n := st.poolUse(name); n > 0 {
		return false, fmt.Errorf("the storage pool %s still holds %d disks: %w", name, n, system.ErrNotEmpty)
	}
	delete(st.Pools, name)
	return true, nil
}

func (v simVirt) Instances(ctx context.Context) ([]system.Instance, error) {
	st, err := v.lockVirt(ctx, "list", "")
	if err != nil {
		return nil, err
	}
	m := v.m
	defer m.mu.Unlock()
	out := make([]system.Instance, 0, len(st.Instances))
	for _, name := range slices.Sorted(maps.Keys(st.Instances)) {
		out = append(out, m.instanceView(st, st.Instances[name]))
	}
	return out, nil
}

func (v simVirt) Instance(ctx context.Context, name string) (system.Instance, error) {
	st, err := v.lockVirt(ctx, "get", name)
	if err != nil {
		return system.Instance{}, err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[name]
	if !ok {
		return system.Instance{}, notFound("instance " + name)
	}
	return m.instanceView(st, in), nil
}

// instanceView is what Incus reports of an instance now. The caller holds
// m.mu.
func (m *Machine) instanceView(st *virtState, in *simInstance) system.Instance {
	s := in.Spec
	out := system.Instance{
		Name: s.Name, Type: s.Type, Description: s.Description, Owner: s.Owner, Pool: s.Pool,
		Config: maps.Clone(s.Config), Devices: map[string]system.Device{}, Volumes: slices.Clone(s.Volumes),
		State: in.State, CreatedAt: in.CreatedAt, StartedAt: in.StartedAt, Guest: in.Guest,
	}
	if out.Config == nil {
		out.Config = map[string]string{}
	}
	out.Config[system.InstanceOwnerKey] = s.Owner
	for k, d := range s.Devices {
		out.Devices[k] = maps.Clone(d)
	}
	out.Consoles = []system.ConsoleKind{system.ConsoleSerial}
	if s.Type == system.InstanceVM {
		out.Consoles = append(out.Consoles, system.ConsoleVGA)
	}
	for _, snap := range in.Snapshots {
		out.Snapshots = append(out.Snapshots, snap.InstanceSnapshot)
	}
	if root, ok := in.Disks["root"]; ok {
		out.Usage.DiskBytes = root.SizeBytes / 5
		if len(root.Data) > 0 {
			out.Usage.DiskBytes = max(out.Usage.DiskBytes, int64(len(root.Data)))
		}
	}
	if in.State == system.StateRunning || in.State == system.StateFrozen {
		up := m.now().Sub(in.StartedAt).Seconds()
		cpus := float64(len(m.cpuList(s.Config["limits.cpu"])))
		out.Usage.CPUSeconds = in.CPUBase + up*cpus*0.04
		out.Usage.MemoryBytes = system.SizeBytes(s.Config["limits.memory"]) * 2 / 5
		out.Usage.Processes = 12 + int(hash(s.Name)%40)
		out.Usage.RxBytes = int64(up) * 2048
		out.Usage.TxBytes = int64(up) * 1024
		out.Addresses = m.instanceAddresses(s)
	}
	return out
}

// cpuList is the CPUs a limits.cpu value gives an instance; one when it is
// empty, as Incus gives.
func (m *Machine) cpuList(v string) []int {
	if v == "" {
		return []int{0}
	}
	if set, err := system.ParseCPUSet(v); err == nil && strings.ContainsAny(v, ",-") {
		return set
	}
	var n int
	fmt.Sscan(v, &n)
	return make([]int, max(n, 1))
}

// instanceAddresses gives a running instance an address on each network
// card's bridge, as a DHCP server there would. The caller holds m.mu.
func (m *Machine) instanceAddresses(s system.InstanceSpec) []system.InstanceAddress {
	var out []system.InstanceAddress
	names := slices.Sorted(maps.Keys(s.Devices))
	nic := 0
	for _, name := range names {
		d := s.Devices[name]
		if d["type"] != "nic" {
			continue
		}
		guest := d["name"]
		if guest == "" {
			guest = fmt.Sprintf("eth%d", nic)
		}
		nic++
		prefix := netip.MustParsePrefix("10.64.0.0/24")
		for _, iface := range m.ifaces {
			if iface.Name != d["parent"] {
				continue
			}
			for _, a := range iface.Addresses {
				if p, err := netip.ParsePrefix(a.CIDR); err == nil && p.Addr().Is4() {
					prefix = p.Masked()
				}
			}
		}
		base := prefix.Addr().As4()
		host := 100 + byte(hash(s.Name+name)%100)
		addr := netip.AddrFrom4([4]byte{base[0], base[1], base[2], host})
		out = append(out, system.InstanceAddress{NIC: guest, Address: addr, Prefix: prefix.Bits(), Scope: "global"})
	}
	return out
}

// The sizes of the simulated image server's images, about those of
// images.linuxcontainers.org.
const (
	simVMImageBytes        = 420 << 20
	simContainerImageBytes = 130 << 20
)

// imageKey names an image the simulated Incus keeps: its type and alias.
func imageKey(t system.InstanceType, alias string) string { return string(t) + "/" + alias }

func (v simVirt) Image(ctx context.Context, src system.InstanceSource, t system.InstanceType) (system.ImageInfo, error) {
	if src.Type != "image" {
		return system.ImageInfo{}, fmt.Errorf("%q isn't an image source: %w", src.Type, system.ErrInvalid)
	}
	m := v.m
	if err := m.lock(ctx); err != nil {
		return system.ImageInfo{}, err
	}
	defer m.mu.Unlock()
	if err := m.record("virt", "image", src.Image); err != nil {
		return system.ImageInfo{}, err
	}
	size := int64(simContainerImageBytes)
	if t == system.InstanceVM {
		size = simVMImageBytes
	}
	sum := sha256.Sum256([]byte(imageKey(t, src.Image)))
	// The image server answers whether Incus runs yet; what Incus keeps
	// is only there once it does.
	cached := m.virt != nil && m.virt.Images[imageKey(t, src.Image)]
	return system.ImageInfo{Fingerprint: hex.EncodeToString(sum[:]), SizeBytes: size, Cached: cached}, nil
}

func (v simVirt) CreateInstance(ctx context.Context, spec system.InstanceSpec) error {
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	m := v.m
	m.delay(ctx, opInstall, 0)
	st, err := v.lockVirt(ctx, "create", spec.Name)
	if err != nil {
		return err
	}
	defer m.mu.Unlock()
	if _, ok := st.Instances[spec.Name]; ok {
		return fmt.Errorf("instance %s: %w", spec.Name, system.ErrExists)
	}
	if spec.Source.Type == "backup" {
		return fmt.Errorf("instance %s is made from its backup, which importing it does: %w", spec.Name, system.ErrInvalid)
	}
	if err := m.checkInstanceHost(st, spec); err != nil {
		return err
	}
	in := &simInstance{Spec: cleanSpec(spec), State: system.StateStopped, CreatedAt: m.now(), Disks: map[string]*simDisk{}}
	switch spec.Source.Type {
	case "image":
		st.Images[imageKey(spec.Type, spec.Source.Image)] = true
		in.Guest = &system.InstanceGuestAgent{OS: imageOS(spec.Source.Image), Hostname: spec.Name}
	case "copy":
		from, ok := st.Instances[spec.Source.Instance]
		if !ok {
			return notFound("instance " + spec.Source.Instance)
		}
		disks := from.Disks
		if spec.Source.Snapshot != "" {
			i := slices.IndexFunc(from.Snapshots, func(s simSnapshot) bool { return s.Name == spec.Source.Snapshot })
			if i < 0 {
				return notFound("snapshot " + spec.Source.Instance + "/" + spec.Source.Snapshot)
			}
			disks = from.Snapshots[i].Disks
		}
		for k, d := range disks {
			in.Disks[k] = d.clone()
		}
		in.Guest = from.Guest
	}
	m.sizeDisks(in)
	st.Instances[spec.Name] = in
	m.logLocked("incus.service", "incusd", 0, 6, fmt.Sprintf("Created instance %s (%s)", spec.Name, spec.Type))
	return nil
}

// cleanSpec keeps what Incus keeps of a spec: everything but its source.
func cleanSpec(spec system.InstanceSpec) system.InstanceSpec {
	out := spec
	out.Config = maps.Clone(spec.Config)
	out.Devices = map[string]system.Device{}
	for k, d := range spec.Devices {
		out.Devices[k] = maps.Clone(d)
	}
	out.Volumes = slices.Clone(spec.Volumes)
	return out
}

func imageOS(alias string) string {
	name, _, _ := strings.Cut(alias, "/")
	if name == "" {
		return "Linux"
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// sizeDisks gives an instance's disks their sizes: the root disk's from its
// device, its volumes' from their specs. The caller holds m.mu.
func (m *Machine) sizeDisks(in *simInstance) {
	for _, d := range in.Spec.Devices {
		if d["type"] == "disk" && d["path"] == "/" {
			size := system.SizeBytes(d["size"])
			if size == 0 {
				size = 10 << 30
			}
			if cur, ok := in.Disks["root"]; ok {
				cur.SizeBytes = max(cur.SizeBytes, size)
			} else {
				in.Disks["root"] = &simDisk{SizeBytes: size}
			}
		}
	}
	for _, vol := range in.Spec.Volumes {
		size := system.SizeBytes(vol.Size)
		if cur, ok := in.Disks[vol.Name]; ok {
			cur.SizeBytes = max(cur.SizeBytes, size)
		} else {
			in.Disks[vol.Name] = &simDisk{SizeBytes: size}
		}
	}
	for name := range in.Disks {
		if name != "root" && !slices.ContainsFunc(in.Spec.Volumes, func(v system.VolumeSpec) bool { return v.Name == name }) {
			delete(in.Disks, name)
		}
	}
}

// checkInstanceHost refuses what a real server would: virtual machines
// without KVM, QEMU or its SPICE module, a TPM without swtpm, a pool or
// media that isn't there and devices the server doesn't have. The caller
// holds m.mu.
func (m *Machine) checkInstanceHost(st *virtState, spec system.InstanceSpec) error {
	if _, ok := st.Pools[spec.Pool]; !ok {
		return notFound("storage pool " + spec.Pool)
	}
	if spec.Type == system.InstanceVM {
		if !m.facts.KVM {
			return fmt.Errorf("this server can't run virtual machines: KVM isn't available: %w", system.ErrInvalid)
		}
		qemu := "qemu-system-x86"
		if m.facts.Arch == "arm64" {
			qemu = "qemu-system-arm"
		}
		// Incus gives every virtual machine a SPICE screen, whatever it
		// is asked for.
		for _, pkg := range []string{qemu, "qemu-system-modules-spice"} {
			if _, ok := m.packages[pkg]; !ok {
				return fmt.Errorf("%s isn't installed: %w", pkg, system.ErrNotFound)
			}
		}
	}
	for name, d := range spec.Devices {
		switch d["type"] {
		case "tpm":
			if _, ok := m.packages["swtpm"]; !ok {
				return fmt.Errorf("device %s: swtpm isn't installed: %w", name, system.ErrNotFound)
			}
		case "disk":
			src := d["source"]
			if src != "" && strings.HasPrefix(src, "/") {
				if n, ok := m.files[src]; !ok || !n.mode.IsRegular() {
					return fmt.Errorf("device %s: %s: %w", name, src, system.ErrNotFound)
				}
			}
		case "pci", "gpu":
			addr := d["address"]
			if addr == "" {
				addr = d["pci"]
			}
			if !m.facts.IOMMU {
				return fmt.Errorf("device %s: the IOMMU is off, so %s can't be passed through: %w", name, addr, system.ErrInvalid)
			}
			if !slices.ContainsFunc(m.facts.PCI, func(p system.PCIDeviceFact) bool { return p.Address == addr }) {
				return fmt.Errorf("device %s: PCI device %s: %w", name, addr, system.ErrNotFound)
			}
		}
	}
	return nil
}

func (v simVirt) UpdateInstance(ctx context.Context, spec system.InstanceSpec) error {
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	st, err := v.lockVirt(ctx, "update", spec.Name)
	if err != nil {
		return err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[spec.Name]
	if !ok {
		return notFound("instance " + spec.Name)
	}
	if in.Spec.Type != spec.Type {
		return fmt.Errorf("instance %s is a %s, which can't become a %s: %w", spec.Name, in.Spec.Type, spec.Type, system.ErrInvalid)
	}
	if in.Spec.Pool != spec.Pool {
		return fmt.Errorf("instance %s keeps its disks in %s: %w", spec.Name, in.Spec.Pool, system.ErrInvalid)
	}
	for _, vol := range spec.Volumes {
		if d, ok := in.Disks[vol.Name]; ok && system.SizeBytes(vol.Size) < d.SizeBytes {
			return fmt.Errorf("volume %s can't shrink: %w", vol.Name, system.ErrInvalid)
		}
	}
	if err := m.checkInstanceHost(st, spec); err != nil {
		return err
	}
	restart := system.UpdateNeedsRestart(m.instanceView(st, in), spec)
	in.Spec = cleanSpec(spec)
	m.sizeDisks(in)
	if restart {
		in.CPUBase = 0
		in.StartedAt = m.now()
		m.logLocked("incus.service", "incusd", 0, 6, "Restarted instance "+spec.Name+" to apply its new settings")
	}
	return nil
}

func (v simVirt) DeleteInstance(ctx context.Context, name string) error {
	st, err := v.lockVirt(ctx, "delete", name)
	if err != nil {
		return err
	}
	m := v.m
	defer m.mu.Unlock()
	if _, ok := st.Instances[name]; !ok {
		return notFound("instance " + name)
	}
	delete(st.Instances, name)
	m.logLocked("incus.service", "incusd", 0, 6, "Deleted instance "+name)
	return nil
}

func (v simVirt) SetInstanceState(ctx context.Context, name string, change system.StateChange) error {
	if err := change.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	m := v.m
	m.delay(ctx, opStart, 0)
	st, err := v.lockVirt(ctx, change.Action, name)
	if err != nil {
		return err
	}
	defer m.mu.Unlock()
	in, ok := st.Instances[name]
	if !ok {
		return notFound("instance " + name)
	}
	switch change.Action {
	case "start":
		if in.State == system.StateRunning {
			return fmt.Errorf("instance %s is already running: %w", name, system.ErrInvalid)
		}
		if err := m.checkInstanceHost(st, in.Spec); err != nil {
			return err
		}
		if err := m.checkStart(st, in); err != nil {
			return err
		}
		if err := m.checkHugepages(st, in); err != nil {
			return err
		}
		in.State, in.StartedAt, in.CPUBase = system.StateRunning, m.now(), 0
		m.bootLog(in)
	case "stop":
		if in.State == system.StateStopped {
			return fmt.Errorf("instance %s isn't running: %w", name, system.ErrInvalid)
		}
		in.State, in.StartedAt = system.StateStopped, time.Time{}
		in.Console = append(in.Console, []byte("\r\n[  OK  ] Reached target System Power Off.\r\n")...)
	case "restart":
		if in.State != system.StateRunning {
			return fmt.Errorf("instance %s isn't running: %w", name, system.ErrInvalid)
		}
		in.StartedAt, in.CPUBase = m.now(), 0
		m.bootLog(in)
	case "freeze":
		if in.State != system.StateRunning {
			return fmt.Errorf("instance %s isn't running: %w", name, system.ErrInvalid)
		}
		in.State = system.StateFrozen
	case "unfreeze":
		if in.State != system.StateFrozen {
			return fmt.Errorf("instance %s isn't frozen: %w", name, system.ErrInvalid)
		}
		in.State = system.StateRunning
	}
	return nil
}

// checkStart refuses to start an instance whose network cards' bridges
// aren't there, or whose passed-through devices another running instance
// has. The caller holds m.mu.
func (m *Machine) checkStart(st *virtState, in *simInstance) error {
	for name, d := range in.Spec.Devices {
		switch d["type"] {
		case "nic":
			if !m.bridgeExists(d["parent"]) {
				return fmt.Errorf("device %s: %s: %w", name, d["parent"], system.ErrNoBridge)
			}
		case "pci", "gpu", "usb":
			for _, other := range st.Instances {
				if other == in || other.State == system.StateStopped {
					continue
				}
				// Containers share a graphics card, as Incus gives each its
				// render and display devices.
				shared := d["type"] == "gpu" && in.Spec.Type == system.InstanceContainer && other.Spec.Type == system.InstanceContainer
				for _, od := range other.Spec.Devices {
					if sameHostDevice(d, od) && !shared {
						return fmt.Errorf("device %s: %s has it already: %w", name, other.Spec.Name, system.ErrExists)
					}
				}
			}
		}
	}
	return nil
}

// sameHostDevice reports whether two devices pass through the same device
// of the server.
func sameHostDevice(a, b system.Device) bool {
	addr := func(d system.Device) string {
		if d["type"] == "pci" {
			return d["address"]
		}
		if d["type"] == "gpu" {
			return d["pci"]
		}
		return ""
	}
	if x := addr(a); x != "" {
		return x == addr(b)
	}
	return a["type"] == "usb" && b["type"] == "usb" && a["vendorid"] == b["vendorid"] && a["productid"] == b["productid"] && a["serial"] == b["serial"]
}

// bridgeExists reports whether a bridge is on the machine: one of its
// interfaces, or one systemd-networkd makes from a .netdev file. The
// caller holds m.mu.
func (m *Machine) bridgeExists(name string) bool {
	if slices.ContainsFunc(m.ifaces, func(i system.Interface) bool { return i.Name == name }) {
		return true
	}
	for p, n := range m.files {
		if strings.HasPrefix(p, system.NetworkdDir+"/") && strings.HasSuffix(p, ".netdev") && bytes.Contains(n.data, []byte("Name="+name+"\n")) {
			return true
		}
	}
	return false
}

// checkHugepages refuses to start a virtual machine backed by huge pages
// when the kernel doesn't keep enough of them free. The caller holds m.mu.
func (m *Machine) checkHugepages(st *virtState, in *simInstance) error {
	if in.Spec.Config["limits.memory.hugepages"] != "true" {
		return nil
	}
	pages := 0
	fmt.Sscan(m.sysctl["vm.nr_hugepages"], &pages)
	page := m.facts.Hugepages.PageBytes
	if page == 0 {
		page = 2 << 20
	}
	used := int64(0)
	for _, other := range st.Instances {
		if other != in && other.State != system.StateStopped && other.Spec.Config["limits.memory.hugepages"] == "true" {
			used += system.SizeBytes(other.Spec.Config["limits.memory"])
		}
	}
	need := system.SizeBytes(in.Spec.Config["limits.memory"])
	if int64(pages)*page-used < need {
		return fmt.Errorf("instance %s needs %d MiB of huge pages, and the kernel keeps %d MiB free: %w", in.Spec.Name, need>>20, (int64(pages)*page-used)>>20, system.ErrInvalid)
	}
	return nil
}

// bootLog writes what the instance's console shows as it boots. The caller
// holds m.mu.
func (m *Machine) bootLog(in *simInstance) {
	name := in.Spec.Name
	var lines []string
	if in.Spec.Type == system.InstanceVM {
		lines = append(lines, "BdsDxe: loading Boot0001 \"UEFI QEMU QEMU HARDDISK\"", "Booting `Debian GNU/Linux'", "[    0.000000] Linux version 6.12.48+deb13-amd64")
	}
	lines = append(lines, "[  OK  ] Started systemd-journald.service - Journal Service.", "[  OK  ] Reached target network-online.target - Network is Online.",
		"[  OK  ] Started ssh.service - OpenBSD Secure Shell server.", "", "Debian GNU/Linux 13 "+name+" ttyS0", "", name+" login: ")
	in.Console = append(in.Console, []byte(strings.Join(lines, "\r\n"))...)
	if len(in.Console) > 64<<10 {
		in.Console = slices.Clone(in.Console[len(in.Console)-64<<10:])
	}
}

func (v simVirt) CreateSnapshot(ctx context.Context, name string, req system.SnapshotRequest) error {
	if err := req.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	m := v.m
	m.delay(ctx, opSnapshot, 0)
	st, err := v.lockVirt(ctx, "snapshot", name+"/"+req.Name)
	if err != nil {
		return err
	}
	defer m.mu.Unlock()
	in, ok := st.Instances[name]
	if !ok {
		return notFound("instance " + name)
	}
	if slices.ContainsFunc(in.Snapshots, func(s simSnapshot) bool { return s.Name == req.Name }) {
		return fmt.Errorf("snapshot %s/%s: %w", name, req.Name, system.ErrExists)
	}
	if req.Stateful && (in.Spec.Type != system.InstanceVM || in.Spec.Config["migration.stateful"] != "true") {
		return fmt.Errorf("a snapshot of %s can only hold its memory when it is a virtual machine with migration.stateful: %w", name, system.ErrInvalid)
	}
	snap := simSnapshot{
		InstanceSnapshot: system.InstanceSnapshot{Name: req.Name, CreatedAt: m.now(), Stateful: req.Stateful && in.State == system.StateRunning},
		Spec:             cleanSpec(in.Spec), Disks: map[string]*simDisk{},
	}
	if req.Expiry != "" {
		snap.ExpiresAt = m.now().Add(expiryDuration(req.Expiry))
	}
	for k, d := range in.Disks {
		snap.Disks[k] = d.clone()
		snap.SizeBytes += d.SizeBytes / 50
	}
	in.Snapshots = append(in.Snapshots, snap)
	return nil
}

// expiryDuration reads an Incus expiry such as 7d.
func expiryDuration(v string) time.Duration {
	if v == "" {
		return 0
	}
	var n int
	fmt.Sscan(v[:len(v)-1], &n)
	unit := map[byte]time.Duration{'H': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour, 'm': 30 * 24 * time.Hour, 'M': time.Minute, 'y': 365 * 24 * time.Hour}[v[len(v)-1]]
	return time.Duration(n) * unit
}

func (v simVirt) RestoreSnapshot(ctx context.Context, name, snapshot string) error {
	st, err := v.lockVirt(ctx, "restore", name+"/"+snapshot)
	if err != nil {
		return err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[name]
	if !ok {
		return notFound("instance " + name)
	}
	i := slices.IndexFunc(in.Snapshots, func(s simSnapshot) bool { return s.Name == snapshot })
	if i < 0 {
		return notFound("snapshot " + name + "/" + snapshot)
	}
	snap := in.Snapshots[i]
	// Restoring a snapshot gives the instance the snapshot's settings back,
	// as Incus does, so a snapshot with settings Racksail wouldn't give it
	// isn't restored.
	view := m.instanceView(st, &simInstance{Spec: snap.Spec, State: system.StateStopped})
	if keys, devices := system.Unmanaged(view); len(keys)+len(devices) > 0 {
		return fmt.Errorf("the snapshot %s of %s has settings Racksail doesn't give an instance (%s): %w", snapshot, name, strings.Join(append(keys, devices...), ", "), system.ErrInvalid)
	}
	in.Spec = cleanSpec(snap.Spec)
	in.Disks = map[string]*simDisk{}
	for k, d := range snap.Disks {
		in.Disks[k] = d.clone()
	}
	m.sizeDisks(in)
	if snap.Stateful {
		in.State, in.StartedAt = system.StateRunning, m.now()
	} else if in.State != system.StateStopped {
		in.StartedAt, in.CPUBase = m.now(), 0
		m.bootLog(in)
	}
	return nil
}

func (v simVirt) DeleteSnapshot(ctx context.Context, name, snapshot string) error {
	st, err := v.lockVirt(ctx, "delete_snapshot", name+"/"+snapshot)
	if err != nil {
		return err
	}
	defer v.m.mu.Unlock()
	in, ok := st.Instances[name]
	if !ok {
		return notFound("instance " + name)
	}
	i := slices.IndexFunc(in.Snapshots, func(s simSnapshot) bool { return s.Name == snapshot })
	if i < 0 {
		return notFound("snapshot " + name + "/" + snapshot)
	}
	in.Snapshots = slices.Delete(in.Snapshots, i, i+1)
	return nil
}

// simBackup is what the simulated Incus writes as an instance's backup:
// the instance as Incus has it, with its root disk. A backup from
// elsewhere may carry what Racksail never sets, such as raw config, other
// profiles or snapshots, which importing it leaves out.
type simBackup struct {
	Format    string                     `json:"format"`
	Spec      system.InstanceSpec        `json:"spec"`
	Profiles  []string                   `json:"profiles,omitempty"`
	Root      *simDisk                   `json:"root"`
	Snapshots []string                   `json:"snapshots,omitempty"`
	Guest     *system.InstanceGuestAgent `json:"guest,omitempty"`
}

// simVolumeBackup is a backup of one of an instance's volumes.
type simVolumeBackup struct {
	Format string            `json:"format"`
	Volume string            `json:"volume"`
	Block  bool              `json:"block,omitempty"`
	Config map[string]string `json:"config,omitempty"`
	Disk   *simDisk          `json:"disk"`
}

const (
	simBackupFormat       = "racksail-sim-incus-backup-2"
	simVolumeBackupFormat = "racksail-sim-incus-volume-backup-1"
)

// SimBackup returns a simulated Incus backup of an instance as another
// server might have written it, with whatever config, devices, profiles and
// snapshots it is given, for tests of what importing one keeps.
func SimBackup(spec system.InstanceSpec, profiles, snapshots []string, rootBytes int64) []byte {
	data, _ := json.Marshal(simBackup{Format: simBackupFormat, Spec: spec, Profiles: profiles, Snapshots: snapshots, Root: &simDisk{SizeBytes: rootBytes}})
	return data
}

func (v simVirt) ExportInstance(ctx context.Context, req system.ExportRequest) error {
	if err := system.ValidVolumeFiles(req.Name, req.Volumes); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	st, err := v.lockVirt(ctx, "export", req.Name)
	if err != nil {
		return err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[req.Name]
	if !ok {
		return notFound("instance " + req.Name)
	}
	spec := cleanSpec(in.Spec)
	spec.Source = system.InstanceSource{Type: "backup"}
	data, err := json.Marshal(simBackup{Format: simBackupFormat, Spec: spec, Root: in.Disks["root"], Guest: in.Guest})
	if err != nil {
		return err
	}
	if err := m.writeFile(req.Path, data, 0o600, system.Owner{}); err != nil {
		return err
	}
	for _, f := range req.Volumes {
		i := slices.IndexFunc(in.Spec.Volumes, func(v system.VolumeSpec) bool { return v.Name == f.Volume })
		disk, ok := in.Disks[f.Volume]
		if i < 0 || !ok {
			return notFound("volume " + f.Volume + " of " + req.Name)
		}
		data, err := json.Marshal(simVolumeBackup{Format: simVolumeBackupFormat, Volume: f.Volume, Block: in.Spec.Volumes[i].Block, Disk: disk})
		if err != nil {
			return err
		}
		if err := m.writeFile(f.Path, data, 0o600, system.Owner{}); err != nil {
			return err
		}
	}
	return nil
}

// readBackup reads a simulated backup file into v, checking its format.
// The caller holds m.mu.
func (m *Machine) readBackup(p, format string, v any) error {
	n, ok := m.files[p]
	if !ok || !n.mode.IsRegular() {
		return notFound(p)
	}
	var head struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal(n.data, &head); err != nil || head.Format != format {
		return fmt.Errorf("%s isn't a backup Incus reads: %w", p, system.ErrInvalid)
	}
	return json.Unmarshal(n.data, v)
}

func (v simVirt) ImportInstance(ctx context.Context, req system.ImportRequest) (system.ImportResult, error) {
	if !system.ValidInstanceName(req.Name) || !system.ValidInstanceName(req.Pool) || req.Owner == "" {
		return system.ImportResult{}, fmt.Errorf("importing %q into %q for %q: %w", req.Name, req.Pool, req.Owner, system.ErrInvalid)
	}
	if err := system.ValidVolumeFiles(req.Name, req.Volumes); err != nil {
		return system.ImportResult{}, fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	st, err := v.lockVirt(ctx, "import", req.Name)
	if err != nil {
		return system.ImportResult{}, err
	}
	m := v.m
	defer m.mu.Unlock()
	var b simBackup
	if err := m.readBackup(req.Path, simBackupFormat, &b); err != nil {
		return system.ImportResult{}, err
	}
	if _, ok := st.Instances[req.Name]; ok {
		return system.ImportResult{}, fmt.Errorf("instance %s: %w", req.Name, system.ErrExists)
	}
	if _, ok := st.Pools[req.Pool]; !ok {
		return system.ImportResult{}, notFound("storage pool " + req.Pool)
	}
	if b.Spec.Type != system.InstanceVM && b.Spec.Type != system.InstanceContainer {
		return system.ImportResult{}, fmt.Errorf("%s holds an instance of type %q: %w", req.Path, b.Spec.Type, system.ErrInvalid)
	}
	disks := map[string]*simDisk{"root": {SizeBytes: 10 << 30}}
	if b.Root != nil {
		disks["root"] = b.Root.clone()
	}
	var volumes []system.VolumeSpec
	for _, f := range req.Volumes {
		var vb simVolumeBackup
		if err := m.readBackup(f.Path, simVolumeBackupFormat, &vb); err != nil {
			return system.ImportResult{}, err
		}
		if vb.Block != (b.Spec.Type == system.InstanceVM) || vb.Disk == nil {
			return system.ImportResult{}, fmt.Errorf("%s isn't a volume %s takes: %w", f.Path, req.Name, system.ErrInvalid)
		}
		disks[f.Volume] = vb.Disk.clone()
		volumes = append(volumes, system.VolumeSpec{Name: f.Volume, Size: strconv.FormatInt(max(vb.Disk.SizeBytes>>30, 1), 10) + "GiB", Block: vb.Block})
	}
	// The backup's devices name its disks after the instance it was taken
	// of; they are this instance's now, in its pool.
	devices := map[string]system.Device{}
	for k, d := range b.Spec.Devices {
		d = maps.Clone(d)
		if d["type"] == "disk" && d["pool"] != "" {
			d["pool"] = req.Pool
			if src, ok := strings.CutPrefix(d["source"], b.Spec.Name+"-"); ok && b.Spec.Name != "" {
				d["source"] = req.Name + "-" + src
			}
		}
		devices[k] = d
	}
	config := maps.Clone(b.Spec.Config)
	if config == nil {
		config = map[string]string{}
	}
	config[system.InstanceOwnerKey] = req.Owner
	view := system.Instance{Name: req.Name, Type: b.Spec.Type, Pool: req.Pool, Config: config, Devices: devices, Volumes: volumes}
	keys, dropped := system.LeftOut(view, req.HostDevices)
	var out system.ImportResult
	for _, k := range keys {
		delete(config, k)
		out.Dropped = append(out.Dropped, "config "+k)
	}
	for _, d := range dropped {
		delete(devices, d)
		out.Dropped = append(out.Dropped, "device "+d)
	}
	for _, p := range b.Profiles {
		out.Dropped = append(out.Dropped, "profile "+p)
	}
	for _, sn := range b.Snapshots {
		out.Dropped = append(out.Dropped, "snapshot "+sn)
	}
	if !system.RootDisk(devices, req.Pool) {
		return system.ImportResult{}, fmt.Errorf("%s holds an instance without a root disk Racksail attaches: %w", req.Path, system.ErrInvalid)
	}
	if b.Spec.Type == system.InstanceContainer && (system.RootMapped(config["volatile.idmap.next"]) || system.RootMapped(config["volatile.idmap.current"])) {
		return system.ImportResult{}, fmt.Errorf("%s holds a container that would run as the server's root: %w", req.Path, system.ErrInvalid)
	}
	spec := system.InstanceSpec{
		Name: req.Name, Type: b.Spec.Type, Description: b.Spec.Description, Owner: req.Owner, Pool: req.Pool,
		Config: map[string]string{}, Devices: devices, Volumes: volumes, Source: system.InstanceSource{Type: "backup"},
	}
	for k, v := range config {
		if k != system.InstanceOwnerKey {
			spec.Config[k] = v
		}
	}
	in := &simInstance{Spec: spec, State: system.StateStopped, CreatedAt: m.now(), Disks: disks, Guest: b.Guest}
	m.sizeDisks(in)
	st.Instances[req.Name] = in
	m.logLocked("incus.service", "incusd", 0, 6, "Imported instance "+req.Name+" from "+req.Path)
	return out, nil
}

func (v simVirt) WriteDisk(ctx context.Context, req system.DiskWrite) error {
	st, err := v.lockVirt(ctx, "write_disk", req.Instance+"/"+req.Disk)
	if err != nil {
		return err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[req.Instance]
	if !ok {
		return notFound("instance " + req.Instance)
	}
	if in.State != system.StateStopped {
		return fmt.Errorf("instance %s must be stopped to write its disks: %w", req.Instance, system.ErrInvalid)
	}
	disk, ok := in.Disks[req.Disk]
	if !ok {
		return notFound("disk " + req.Instance + "/" + req.Disk)
	}
	if _, ok := m.programs["/usr/bin/qemu-img"]; !ok {
		if _, installed := m.packages["qemu-utils"]; !installed {
			return fmt.Errorf("qemu-img isn't installed: %w", system.ErrNotFound)
		}
	}
	n, ok := m.files[req.Image]
	if !ok || !n.mode.IsRegular() {
		return notFound(req.Image)
	}
	info := simImageInfo(n.data)
	if info.Format != req.Format {
		return fmt.Errorf("%s is a %s image, not %s: %w", req.Image, info.Format, req.Format, system.ErrInvalid)
	}
	if info.VirtualBytes > disk.SizeBytes {
		return fmt.Errorf("%s holds a disk of %d bytes, larger than the %d bytes of %s: %w", req.Image, info.VirtualBytes, disk.SizeBytes, req.Disk, system.ErrTooLarge)
	}
	disk.Data = slices.Clone(n.data)
	return nil
}

func (v simVirt) ReadDisk(ctx context.Context, req system.DiskRead) error {
	st, err := v.lockVirt(ctx, "read_disk", req.Instance+"/"+req.Disk)
	if err != nil {
		return err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[req.Instance]
	if !ok {
		return notFound("instance " + req.Instance)
	}
	disks := in.Disks
	if req.Snapshot != "" {
		i := slices.IndexFunc(in.Snapshots, func(s simSnapshot) bool { return s.Name == req.Snapshot })
		if i < 0 {
			return notFound("snapshot " + req.Instance + "/" + req.Snapshot)
		}
		disks = in.Snapshots[i].Disks
	} else if in.State != system.StateStopped {
		return fmt.Errorf("instance %s must be stopped to read its disks: %w", req.Instance, system.ErrInvalid)
	}
	disk, ok := disks[req.Disk]
	if !ok {
		return notFound("disk " + req.Instance + "/" + req.Disk)
	}
	return m.writeFile(req.Path, simImage(req.Format, disk.SizeBytes, disk.Data), 0o600, system.Owner{})
}

// Simulated disk images start with a header that says their format and the
// size of the disk they hold, as qcow2 images do.
const simImageMagic = "RSDISK"

// SimDiskImage returns a simulated disk image file of a format, holding a
// disk of size bytes, for tests and development.
func SimDiskImage(format string, size int64, content []byte) []byte {
	return simImage(format, size, content)
}

func simImage(format string, size int64, content []byte) []byte {
	return append([]byte(fmt.Sprintf("%s %s %d\n", simImageMagic, format, size)), content...)
}

// simImageInfo reads a simulated image's header; anything else is a raw
// disk as large as the file.
func simImageInfo(data []byte) system.DiskImageInfo {
	var format string
	var size int64
	if line, _, ok := bytes.Cut(data, []byte("\n")); ok && bytes.HasPrefix(line, []byte(simImageMagic+" ")) {
		if _, err := fmt.Sscanf(string(line), simImageMagic+" %s %d", &format, &size); err == nil {
			return system.DiskImageInfo{Format: format, VirtualBytes: size, FileBytes: int64(len(data))}
		}
	}
	return system.DiskImageInfo{Format: "raw", VirtualBytes: int64(len(data)), FileBytes: int64(len(data))}
}

func (v simVirt) DiskImage(ctx context.Context, p string) (system.DiskImageInfo, error) {
	m := v.m
	if err := m.lock(ctx); err != nil {
		return system.DiskImageInfo{}, err
	}
	defer m.mu.Unlock()
	if err := m.record("virt", "disk_image", p); err != nil {
		return system.DiskImageInfo{}, err
	}
	n, ok := m.files[p]
	if !ok || !n.mode.IsRegular() {
		return system.DiskImageInfo{}, notFound(p)
	}
	return simImageInfo(n.data), nil
}

func (v simVirt) Console(ctx context.Context, name string, kind system.ConsoleKind) (system.Console, error) {
	st, err := v.lockVirt(ctx, "console", name+"/"+string(kind))
	if err != nil {
		return nil, err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[name]
	if !ok {
		return nil, notFound("instance " + name)
	}
	if in.State == system.StateStopped {
		return nil, fmt.Errorf("instance %s isn't running: %w", name, system.ErrInvalid)
	}
	switch kind {
	case system.ConsoleSerial:
		c := newSimConsole(name)
		c.push(in.Console)
		return c, nil
	case system.ConsoleVGA:
		if in.Spec.Type != system.InstanceVM {
			return nil, fmt.Errorf("instance %s is a container, which has no screen: %w", name, system.ErrInvalid)
		}
		return newSimScreen(name, m.hostnameLocked()), nil
	}
	return nil, fmt.Errorf("console %q: %w", kind, system.ErrInvalid)
}

func (m *Machine) hostnameLocked() string { return m.hostname }

// simMigrations are the instances being moved between simulated servers,
// by the URL of the sending server's migration, for the receiving server
// to pull.
var simMigrations = struct {
	sync.Mutex
	by map[string]simMigration
}{by: map[string]simMigration{}}

type simMigration struct {
	from     *Machine
	name     string
	secrets  map[string]string
	instance *simInstance
	done     bool
}

func (v simVirt) SendInstance(ctx context.Context, name string, req system.MigrationSend) (system.MigrationSource, error) {
	if err := req.Validate(); err != nil {
		return system.MigrationSource{}, fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	st, err := v.lockVirt(ctx, "send", name)
	if err != nil {
		return system.MigrationSource{}, err
	}
	m := v.m
	defer m.mu.Unlock()
	in, ok := st.Instances[name]
	if !ok {
		return system.MigrationSource{}, notFound("instance " + name)
	}
	if req.Live {
		if in.Spec.Type != system.InstanceVM || in.Spec.Config["migration.stateful"] != "true" {
			return system.MigrationSource{}, fmt.Errorf("instance %s can only move while it runs when it is a virtual machine with live migration on: %w", name, system.ErrInvalid)
		}
		if in.State != system.StateRunning {
			return system.MigrationSource{}, fmt.Errorf("instance %s isn't running: %w", name, system.ErrInvalid)
		}
	} else if in.State != system.StateStopped {
		return system.MigrationSource{}, fmt.Errorf("instance %s must be stopped to move it without live migration: %w", name, system.ErrInvalid)
	}
	for k, d := range in.Spec.Devices {
		if t := d["type"]; t == "pci" || t == "gpu" || t == "usb" {
			return system.MigrationSource{}, fmt.Errorf("instance %s has the server's own device %s passed through, which can't move with it: %w", name, k, system.ErrInvalid)
		}
	}
	st.Listen = req.Listen
	sum := sha256.Sum256([]byte(m.facts.MachineID + name + m.now().String()))
	id := hex.EncodeToString(sum[:16])
	src := system.MigrationSource{
		Operation:   "https://" + req.Listen + "/1.0/operations/" + id,
		Certificate: simIncusCertificate,
		Secrets:     map[string]string{"control": hex.EncodeToString(sum[16:24]), "fs": hex.EncodeToString(sum[24:32])},
		Live:        req.Live,
	}
	copied := &simInstance{Spec: cleanSpec(in.Spec), State: in.State, CreatedAt: in.CreatedAt, StartedAt: in.StartedAt, Disks: map[string]*simDisk{}, Guest: in.Guest}
	for k, d := range in.Disks {
		copied.Disks[k] = d.clone()
	}
	copied.Snapshots = append(copied.Snapshots, in.Snapshots...)
	simMigrations.Lock()
	simMigrations.by[src.Operation] = simMigration{from: m, name: name, secrets: maps.Clone(src.Secrets), instance: copied}
	simMigrations.Unlock()
	return src, nil
}

func (v simVirt) ReceiveInstance(ctx context.Context, spec system.InstanceSpec, src system.MigrationSource) error {
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	if err := src.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	simMigrations.Lock()
	mig, ok := simMigrations.by[src.Operation]
	simMigrations.Unlock()
	if !ok || mig.done || !maps.Equal(mig.secrets, src.Secrets) {
		return fmt.Errorf("the sending server has no migration %s: %w", src.Operation, system.ErrNotFound)
	}
	st, err := v.lockVirt(ctx, "receive", spec.Name)
	if err != nil {
		return err
	}
	m := v.m
	defer m.mu.Unlock()
	if _, ok := st.Instances[spec.Name]; ok {
		return fmt.Errorf("instance %s: %w", spec.Name, system.ErrExists)
	}
	if err := m.checkInstanceHost(st, spec); err != nil {
		return err
	}
	in := mig.instance
	in.Spec = cleanSpec(spec)
	if src.Live {
		in.State = system.StateRunning
	} else {
		in.State, in.StartedAt = system.StateStopped, time.Time{}
	}
	m.sizeDisks(in)
	st.Instances[spec.Name] = in
	simMigrations.Lock()
	mig.done = true
	simMigrations.by[src.Operation] = mig
	simMigrations.Unlock()
	return nil
}

// CompleteSend finishes moving an instance away: once the receiving server
// pulled it, the sending server deletes its own copy, even when it lost
// track of the move. Once no move is left, Incus stops answering other
// servers.
func (v simVirt) CompleteSend(ctx context.Context, name string) error {
	st, err := v.lockVirt(ctx, "complete_send", name)
	if err != nil {
		return err
	}
	defer v.m.mu.Unlock()
	simMigrations.Lock()
	defer simMigrations.Unlock()
	for u, mg := range simMigrations.by {
		if mg.from != v.m || mg.name != name {
			continue
		}
		if !mg.done {
			return fmt.Errorf("the receiving server hasn't pulled %s: %w", name, system.ErrInvalid)
		}
		delete(simMigrations.by, u)
	}
	delete(st.Instances, name)
	v.stopListening(st)
	return nil
}

// AbortSend gives up moving an instance away, keeping it here.
func (v simVirt) AbortSend(ctx context.Context, name string) error {
	st, err := v.lockVirt(ctx, "abort_send", name)
	if err != nil {
		return err
	}
	defer v.m.mu.Unlock()
	simMigrations.Lock()
	defer simMigrations.Unlock()
	for u, mg := range simMigrations.by {
		if mg.from == v.m && mg.name == name {
			delete(simMigrations.by, u)
		}
	}
	v.stopListening(st)
	return nil
}

// stopListening has the simulated Incus stop answering other servers once
// none of its instances is being moved. The caller holds m.mu and
// simMigrations.
func (v simVirt) stopListening(st *virtState) {
	for _, mg := range simMigrations.by {
		if mg.from == v.m {
			return
		}
	}
	st.Listen = ""
}

// simConsole is a simulated text console: it shows what the instance
// printed, echoes what is typed and answers a login prompt.
type simConsole struct {
	name   string
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	line   []byte
	closed bool
	cols   int
	rows   int
}

func newSimConsole(name string) *simConsole {
	c := &simConsole{name: name, cols: 80, rows: 24}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *simConsole) push(b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf.Write(b)
	c.cond.Broadcast()
}

func (c *simConsole) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.buf.Len() == 0 && !c.closed {
		c.cond.Wait()
	}
	if c.buf.Len() == 0 {
		return 0, io.EOF
	}
	return c.buf.Read(p)
}

func (c *simConsole) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	for _, b := range p {
		switch b {
		case '\r', '\n':
			typed := strings.TrimSpace(string(c.line))
			c.line = c.line[:0]
			c.buf.WriteString("\r\n")
			if typed != "" {
				c.buf.WriteString("Password: ")
				continue
			}
			c.buf.WriteString(c.name + " login: ")
		case 0x7f, 0x08:
			if len(c.line) > 0 {
				c.line = c.line[:len(c.line)-1]
				c.buf.WriteString("\b \b")
			}
		default:
			c.line = append(c.line, b)
			c.buf.WriteByte(b)
		}
	}
	c.cond.Broadcast()
	return len(p), nil
}

func (c *simConsole) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.cond.Broadcast()
	return nil
}

func (c *simConsole) Resize(cols, rows int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cols, c.rows = cols, rows
	return nil
}

// seedHostDevices gives the machine the PCI and USB devices of a small
// server with a graphics card for passthrough, and its huge pages.
func (m *Machine) seedHostDevices(arch string, noVirtualization bool) {
	group := func(g int) int {
		if noVirtualization {
			return -1
		}
		return g
	}
	m.facts.PCI = []system.PCIDeviceFact{
		{Address: "0000:00:00.0", VendorID: "8086", DeviceID: "4650", Vendor: "Intel Corporation", Name: "Alder Lake-S Host Bridge", Class: "0600", IOMMUGroup: group(0)},
		{Address: "0000:00:02.0", VendorID: "8086", DeviceID: "4680", Vendor: "Intel Corporation", Name: "AlderLake-S GT1 [UHD Graphics 770]", Class: "0300", IOMMUGroup: group(1), Driver: "i915", BootVGA: true},
		{Address: "0000:00:01.0", VendorID: "8086", DeviceID: "460d", Vendor: "Intel Corporation", Name: "12th Gen Core Processor PCI Express x16 Controller", Class: "0604", IOMMUGroup: group(2), Driver: "pcieport"},
		{Address: "0000:01:00.0", VendorID: "10de", DeviceID: "2684", Vendor: "NVIDIA Corporation", Name: "AD102 [GeForce RTX 4090]", Class: "0300", IOMMUGroup: group(2), Driver: "vfio-pci"},
		{Address: "0000:01:00.1", VendorID: "10de", DeviceID: "22ba", Vendor: "NVIDIA Corporation", Name: "AD102 High Definition Audio Controller", Class: "0403", IOMMUGroup: group(2), Driver: "vfio-pci"},
		{Address: "0000:00:14.0", VendorID: "8086", DeviceID: "7ae0", Vendor: "Intel Corporation", Name: "Alder Lake-S PCH USB 3.2 Gen 2x2 XHCI Controller", Class: "0c03", IOMMUGroup: group(3), Driver: "xhci_hcd"},
		{Address: "0000:00:14.2", VendorID: "8086", DeviceID: "7aa7", Vendor: "Intel Corporation", Name: "Alder Lake-S PCH Shared SRAM", Class: "0500", IOMMUGroup: group(3)},
		{Address: "0000:00:17.0", VendorID: "8086", DeviceID: "7ae2", Vendor: "Intel Corporation", Name: "Alder Lake-S PCH SATA Controller [AHCI Mode]", Class: "0106", IOMMUGroup: group(4), Driver: "ahci"},
		{Address: "0000:02:00.0", VendorID: "144d", DeviceID: "a80a", Vendor: "Samsung Electronics Co Ltd", Name: "NVMe SSD Controller PM9A1/PM9A3/980PRO", Class: "0108", IOMMUGroup: group(5), Driver: "nvme", HostUses: []string{"disk nvme0n1"}},
		{Address: "0000:03:00.0", VendorID: "8086", DeviceID: "125c", Vendor: "Intel Corporation", Name: "Ethernet Controller I226-V", Class: "0200", IOMMUGroup: group(6), Driver: "igc", HostUses: []string{"network card enp3s0"}},
		{Address: "0000:04:00.0", VendorID: "8086", DeviceID: "1533", Vendor: "Intel Corporation", Name: "I210 Gigabit Network Connection", Class: "0200", IOMMUGroup: group(7), Driver: "igb"},
	}
	if arch == "arm64" {
		m.facts.PCI = []system.PCIDeviceFact{
			{Address: "0000:00:00.0", VendorID: "1def", DeviceID: "e100", Vendor: "Ampere Computing, LLC", Name: "Altra PCI Express Root Complex A", Class: "0604", IOMMUGroup: group(0), Driver: "pcieport"},
			{Address: "0000:01:00.0", VendorID: "1002", DeviceID: "73ff", Vendor: "Advanced Micro Devices, Inc. [AMD/ATI]", Name: "Navi 23 [Radeon RX 6600]", Class: "0300", IOMMUGroup: group(1), Driver: "amdgpu"},
			{Address: "0000:01:00.1", VendorID: "1002", DeviceID: "ab28", Vendor: "Advanced Micro Devices, Inc. [AMD/ATI]", Name: "Navi 21/23 HDMI/DP Audio Controller", Class: "0403", IOMMUGroup: group(1), Driver: "snd_hda_intel"},
			{Address: "0000:02:00.0", VendorID: "144d", DeviceID: "a80a", Vendor: "Samsung Electronics Co Ltd", Name: "NVMe SSD Controller PM9A1/PM9A3/980PRO", Class: "0108", IOMMUGroup: group(2), Driver: "nvme", HostUses: []string{"disk nvme0n1"}},
			{Address: "0000:03:00.0", VendorID: "8086", DeviceID: "125c", Vendor: "Intel Corporation", Name: "Ethernet Controller I226-V", Class: "0200", IOMMUGroup: group(3), Driver: "igc", HostUses: []string{"network card enp3s0"}},
		}
	}
	m.facts.USB = []system.USBDeviceFact{
		{Path: "1-0:1.0", Bus: 1, Device: 1, VendorID: "1d6b", ProductID: "0002", Manufacturer: "Linux Foundation", Product: "2.0 root hub", SpeedMbps: 480, Hub: true},
		{Path: "1-3", Bus: 1, Device: 2, VendorID: "10c4", ProductID: "ea60", Manufacturer: "Silicon Labs", Product: "Sonoff Zigbee 3.0 USB Dongle Plus", Serial: "a2d1f4c63e10ed11b4a5d1d6c1b2c3d4", SpeedMbps: 12},
		{Path: "1-4", Bus: 1, Device: 3, VendorID: "051d", ProductID: "0002", Manufacturer: "American Power Conversion", Product: "Back-UPS ES 700G FW:871.O4 .I USB FW:O4", Serial: "5B1234T56789", SpeedMbps: 12},
		{Path: "1-5", Bus: 1, Device: 4, VendorID: "0781", ProductID: "5583", Manufacturer: "SanDisk", Product: "Ultra Fit", Serial: "4C530001071117104425", SpeedMbps: 480},
	}
	m.facts.Hugepages = system.HugepagesFact{PageBytes: 2 << 20}
}

// syncHugepages keeps the huge pages fact in line with vm.nr_hugepages, as
// the kernel's own counters are. The caller holds m.mu.
func (m *Machine) syncHugepages() {
	pages := 0
	fmt.Sscan(m.sysctl["vm.nr_hugepages"], &pages)
	page := m.facts.Hugepages.PageBytes
	if page == 0 {
		page = 2 << 20
	}
	// The kernel can't keep more than about half the memory as huge pages
	// once the server has run a while.
	pages = min(pages, int(m.facts.MemoryBytes/2/page))
	used := 0
	if m.virt != nil {
		for _, in := range m.virt.Instances {
			if in.State != system.StateStopped && in.Spec.Config["limits.memory.hugepages"] == "true" {
				used += int(system.SizeBytes(in.Spec.Config["limits.memory"]) / page)
			}
		}
	}
	m.facts.Hugepages = system.HugepagesFact{PageBytes: page, Total: pages, Free: max(pages-used, 0)}
}

// virtSnapshot sorts what persist keeps, so a saved machine reads the same
// each time.
func (st *virtState) sorted() *virtState {
	if st == nil {
		return nil
	}
	for _, in := range st.Instances {
		sort.SliceStable(in.Snapshots, func(i, j int) bool { return in.Snapshots[i].CreatedAt.Before(in.Snapshots[j].CreatedAt) })
	}
	return st
}
