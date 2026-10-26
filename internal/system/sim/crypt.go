package sim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// luksVolume is a LUKS container on a device of the simulated server: the
// key that opens it, by its hash, and the filesystem in it, which shows
// once it is open.
type luksVolume struct {
	Key    string `json:"key"`
	UUID   string `json:"uuid"`
	FSType string `json:"fsType,omitempty"`
	Label  string `json:"label,omitempty"`
	Inner  string `json:"inner,omitempty"`
}

// openVolume is an open container: the device it is on and the block
// device it is opened as.
type openVolume struct {
	Device   string       `json:"device"`
	ReadOnly bool         `json:"readOnly"`
	Volume   *system.Disk `json:"volume"`
}

// luksHeader is what a LUKS2 header takes of its device.
const luksHeader = 16 << 20

func keyHash(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

// EncryptDevice puts what a device holds in a LUKS container the key
// opens, as a disk moved in from a server that encrypted it arrives: the
// filesystem on it shows only once the container is open.
func (m *Machine) EncryptDevice(device string, key []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, p := m.findDevice(device)
	if d == nil {
		return notFound("device " + device)
	}
	fs, label, uuid, kernel := d.FSType, d.Label, d.UUID, d.Path
	if p != nil {
		fs, label, uuid, kernel = p.FSType, p.Label, p.UUID, p.Path
	}
	m.luks[kernel] = &luksVolume{Key: keyHash(key), UUID: m.fsUUID(kernel, system.FSTypeLUKS, ""), FSType: fs, Label: label, Inner: uuid}
	m.setDeviceFS(kernel, system.FSTypeLUKS, "", m.luks[kernel].UUID)
	m.changed()
	return nil
}

// openOn returns the container open on a device. The caller holds m.mu.
func (m *Machine) openOn(kernel string) (string, *openVolume) {
	for name, v := range m.crypts {
		if v.Device == kernel {
			return name, v
		}
	}
	return "", nil
}

// volumeOf returns the open container a block device is. The caller holds
// m.mu.
func (m *Machine) volumeOf(dev string) *openVolume {
	for _, v := range m.crypts {
		if v.Volume.Path == dev || v.Volume.ByID == dev || v.Volume.Name == dev {
			return v
		}
	}
	return nil
}

// cryptVolumes are the open containers as block devices, sorted by name.
// The caller holds m.mu.
func (m *Machine) cryptVolumes() []*system.Disk {
	names := make([]string, 0, len(m.crypts))
	for name := range m.crypts {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]*system.Disk, 0, len(names))
	for _, name := range names {
		out = append(out, m.crypts[name].Volume)
	}
	return out
}

// closeVolume closes a container, keeping the filesystem made in it for
// the next time it opens. The caller holds m.mu.
func (m *Machine) closeVolume(name string) {
	v := m.crypts[name]
	if v == nil {
		return
	}
	if l := m.luks[v.Device]; l != nil {
		l.FSType, l.Label, l.Inner = v.Volume.FSType, v.Volume.Label, v.Volume.UUID
	}
	m.moveDevice(v.Volume.Path, v.Device)
	delete(m.crypts, name)
}

// moveDevice has the Btrfs filesystems and ZFS pools that live on one
// device live on another, as a filesystem in a container lives on the
// volume it opens as while it is open and on its device while it is
// closed. The caller holds m.mu.
func (m *Machine) moveDevice(from, to string) {
	for key, fsys := range m.btrfsFS {
		if i := slices.Index(fsys.devices, from); i >= 0 {
			fsys.devices[i] = to
			if key == from {
				delete(m.btrfsFS, key)
				m.btrfsFS[to] = fsys
			}
		}
	}
	for _, p := range m.zpools {
		for vi := range p.Vdevs {
			for di := range p.Vdevs[vi].Devices {
				if p.Vdevs[vi].Devices[di].Kernel == from {
					p.Vdevs[vi].Devices[di].Kernel = to
				}
			}
		}
	}
}

type simCrypt struct{ m *Machine }

func (c simCrypt) Containers(ctx context.Context) ([]system.CryptContainer, error) {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	out := []system.CryptContainer{}
	for _, d := range m.cryptVolumes() {
		v := m.volumeOf(d.Path)
		name, _ := system.CryptName(d.ByID)
		vol := *d
		vol.MountPoints = m.mountPointsOf(d.Path)
		out = append(out, system.CryptContainer{Name: name, Device: v.Device, ReadOnly: v.ReadOnly, Volume: vol})
	}
	return out, nil
}

// luksOn returns the container on a device, by its kernel path. The
// caller holds m.mu.
func (m *Machine) luksOn(device string) (string, *luksVolume, error) {
	kernel, _, ok := m.kernelPath(device)
	if !ok {
		return "", nil, notFound("device " + device)
	}
	l := m.luks[kernel]
	if l == nil {
		return kernel, nil, invalid("%s is not a valid LUKS device", device)
	}
	return kernel, l, nil
}

func (c simCrypt) Open(ctx context.Context, device, name string, key []byte, readOnly bool) error {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("crypt", "open", device+" "+name); err != nil {
		return err
	}
	if !system.ValidCryptName(name) {
		return invalid("encrypted volume name %q", name)
	}
	kernel, l, err := m.luksOn(device)
	if err != nil {
		return err
	}
	if l.Key != keyHash(key) {
		return invalid("no key available with this passphrase")
	}
	if _, ok := m.crypts[name]; ok {
		return fmt.Errorf("device %s already exists: %w", name, system.ErrExists)
	}
	if other, _ := m.openOn(kernel); other != "" {
		return invalid("%s is in use by %s", device, other)
	}
	minor := 0
	for {
		if !slices.ContainsFunc(m.cryptVolumes(), func(d *system.Disk) bool { return d.Name == fmt.Sprintf("dm-%d", minor) }) {
			break
		}
		minor++
	}
	m.crypts[name] = &openVolume{Device: kernel, ReadOnly: readOnly, Volume: &system.Disk{
		Name: fmt.Sprintf("dm-%d", minor), Path: "/dev/mapper/" + name, ByID: system.CryptByID(name), Transport: "crypt",
		SizeBytes: max(0, m.deviceSize(kernel)-luksHeader), FSType: l.FSType, Label: l.Label, UUID: l.Inner,
	}}
	m.moveDevice(kernel, "/dev/mapper/"+name)
	m.changed()
	return nil
}

func (c simCrypt) Close(ctx context.Context, name string) error {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("crypt", "close", name); err != nil {
		return err
	}
	v := m.crypts[name]
	if v == nil {
		return notFound("encrypted volume " + name)
	}
	if mounts := m.mountPointsOf(v.Volume.Path); len(mounts) > 0 {
		return invalid("%s is still in use: mounted at %s", name, mounts[0])
	}
	if p := m.zpoolOf(v.Volume.Path); p != nil && p.Imported {
		return invalid("%s is still in use by the ZFS pool %s", name, p.Name)
	}
	m.closeVolume(name)
	m.changed()
	return nil
}

func (c simCrypt) Opens(ctx context.Context, device string, key []byte) (bool, error) {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	_, l, err := m.luksOn(device)
	if err != nil {
		return false, err
	}
	return l.Key == keyHash(key), nil
}

func (c simCrypt) Format(ctx context.Context, device string, key []byte) error {
	m := c.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("crypt", "format", device); err != nil {
		return err
	}
	if err := system.CheckCryptKey(key); err != nil {
		return err
	}
	if err := m.deviceFree(device); err != nil {
		return err
	}
	kernel, _, ok := m.kernelPath(device)
	if !ok {
		return notFound("device " + device)
	}
	m.luks[kernel] = &luksVolume{Key: keyHash(key), UUID: m.fsUUID(kernel, system.FSTypeLUKS, "")}
	m.setDeviceFS(kernel, system.FSTypeLUKS, "", m.luks[kernel].UUID)
	m.changed()
	return nil
}
