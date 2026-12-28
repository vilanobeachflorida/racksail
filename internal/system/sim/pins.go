package sim

import (
	"context"
	"io/fs"
	"path"
	"slices"
	"sort"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// simPin is what the simulated server mounted on a pin: the source as it
// was reached, whether the pin is read-only, and the node the source was,
// which tells a directory put in its place from the one pinned, as a
// device and inode number would.
type simPin struct {
	Root     string `json:"root"`
	Rel      string `json:"rel"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	// Device is what the source was mounted from, with the filesystem on it,
	// and MountReadOnly whether it was mounted read-only, which the pin stays.
	Device        string `json:"device,omitempty"`
	FSType        string `json:"fsType,omitempty"`
	MountReadOnly bool   `json:"mountReadOnly,omitempty"`
	// node is nil for a pin read back from a saved machine, which takes
	// what is at its source then.
	node *node
}

// source is the path the pin was made from.
func (p *simPin) source() string { return path.Join(p.Root, p.Rel) }

// pinTable returns the machine's pins, by target, making them the first
// time. The caller holds m.mu.
func (m *Machine) pinTable() map[string]*simPin {
	if m.pins == nil {
		m.pins = map[string]*simPin{}
	}
	return m.pins
}

type simPins struct{ m *Machine }

// pinSource reaches what rel names below root as the server does: no link
// on the way is followed, and the last name isn't a link either. The
// caller holds m.mu.
func (m *Machine) pinSource(root, rel string) (string, *node, error) {
	clean, err := system.CleanTreeName(rel)
	if err != nil {
		return "", nil, err
	}
	if clean == "." {
		return "", nil, invalid("%s itself isn't pinned", root)
	}
	src := path.Join(root, clean)
	for dir := src; dir != root && isUnder(dir, root); dir = path.Dir(dir) {
		if n, ok := m.files[dir]; ok && n.mode&fs.ModeSymlink != 0 {
			return "", nil, invalid("%s is a symbolic link, which isn't followed here", dir)
		}
	}
	n, ok := m.files[src]
	if !ok {
		return "", nil, notFound(src)
	}
	return clean, n, nil
}

func (p simPins) Pin(ctx context.Context, root, rel, target string, readOnly bool) error {
	if err := system.CheckPinTarget(target); err != nil {
		return err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	clean, n, err := m.pinSource(root, rel)
	if err != nil {
		return err
	}
	if err := m.record("pins", "pin", target); err != nil {
		return err
	}
	// The directories on the way, which only root enters, and the pin,
	// a directory for a directory and an empty file for anything else.
	now := m.now()
	var dirs []string
	for d := path.Dir(target); isUnder(d, system.PinsDir); d = path.Dir(d) {
		dirs = append([]string{d}, dirs...)
	}
	for _, d := range dirs {
		if _, ok := m.files[d]; !ok {
			m.files[d] = &node{mode: fs.ModeDir | 0o700, modTime: now}
		}
	}
	if have, ok := m.files[target]; !ok || have.mode.IsDir() != n.mode.IsDir() {
		pin := &node{mode: 0o600, modTime: now}
		if n.mode.IsDir() {
			pin.mode = fs.ModeDir | 0o700
		}
		m.files[target] = pin
	}
	pin := &simPin{Root: root, Rel: clean, ReadOnly: readOnly, node: n}
	if mt, ok := m.mountOf(pin.source()); ok {
		pin.Device, pin.FSType, pin.MountReadOnly = mt.Source, mt.FSType, slices.Contains(mt.Options, "ro")
	}
	m.pinTable()[target] = pin
	return nil
}

// pinnedReadOnly reports whether a pin still has a device mounted as it was
// when it was read-only. The caller holds m.mu.
func (m *Machine) pinnedReadOnly(device string) bool {
	for _, pin := range m.pins {
		if pin.Device == device && pin.MountReadOnly {
			return true
		}
	}
	return false
}

func (p simPins) Pinned(ctx context.Context, root, rel, target string, readOnly bool) (bool, error) {
	if err := system.CheckPinTarget(target); err != nil {
		return false, err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	_, n, err := m.pinSource(root, rel)
	if err != nil {
		return false, err
	}
	pin, ok := m.pinTable()[target]
	if !ok {
		return false, nil
	}
	if pin.node == nil {
		pin.node = m.files[pin.source()]
	}
	mt, ok := m.mountOf(pin.source())
	want := readOnly || ok && slices.Contains(mt.Options, "ro")
	return pin.node == n && (pin.ReadOnly || pin.MountReadOnly) == want, nil
}

func (p simPins) Unpin(ctx context.Context, target string) error {
	if err := system.CheckPinTarget(target); err != nil {
		return err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	var gone []string
	for t := range m.pinTable() {
		if isUnder(t, target) {
			gone = append(gone, t)
		}
	}
	_, there := m.files[target]
	if len(gone) == 0 && !there {
		return nil
	}
	if err := m.record("pins", "unpin", target); err != nil {
		return err
	}
	for _, t := range gone {
		delete(m.pins, t)
	}
	m.removeTree(target)
	return nil
}

// pinnedSource is what the pin at p holds, by the path it was made from.
// The caller holds m.mu.
func (m *Machine) pinnedSource(p string) (string, bool) {
	pin, ok := m.pinTable()[p]
	if !ok {
		return "", false
	}
	return pin.source(), true
}

// Pins returns what each pin holds, by the path it was made from, for
// tests.
func (m *Machine) Pins() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	targets := make([]string, 0, len(m.pinTable()))
	for t := range m.pins {
		targets = append(targets, t)
	}
	sort.Strings(targets)
	for _, t := range targets {
		out[t] = m.pins[t].source()
	}
	return out
}

// pinsRebooted empties the pins, as a boot empties /run. The caller holds
// m.mu.
func (m *Machine) pinsRebooted() {
	m.pins = nil
	m.removeTree(system.PinsDir)
}
