package sim

import (
	"context"
	"io/fs"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A server that runs from a stick can make a spare one. What is on that one
// is only among the machine's files while it is mounted; the rest of the
// time spareFiles has it, in a folder for each file system.
const spareFiles = "/dev/.sticks"

func init() { RegisterProgram("/usr/sbin/grub-install", grubProgram) }

// grubProgram makes a stick start on machines with BIOS.
func grubProgram(_ context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	disk := cmd.Args[len(cmd.Args)-1]
	if d, p := m.findDevice(disk); d == nil || p != nil {
		return exitWith(1, "grub-install: error: cannot find a GRUB drive for %s.  Check your device.map.", disk)
	}
	return system.Output{}, nil
}

func spareOf(device string) string { return path.Join(spareFiles, path.Base(device)) }

// clearSpare empties the file system a stick has just got. The caller holds
// m.mu.
func (m *Machine) clearSpare(device string) {
	m.forgetSpare(device)
	m.mkdirs(spareOf(device))
	m.files[device] = &node{mode: fs.ModeDevice | 0o660, modTime: m.now()}
}

// forgetSpare takes a stick's file system out of the machine. The caller
// holds m.mu.
func (m *Machine) forgetSpare(device string) {
	dir := spareOf(device)
	if m.files[dir] == nil {
		return
	}
	for p := range m.files {
		if p == device || p == dir || strings.HasPrefix(p, dir+"/") {
			delete(m.files, p)
		}
	}
}

// showSpare puts the files of a stick where it is mounted, and hideSpare
// takes them away from there. The caller holds m.mu.
func (m *Machine) showSpare(device, target string) {
	if dir := spareOf(device); m.files[dir] != nil {
		m.moveBelow(dir, target)
	}
}

func (m *Machine) hideSpare(device, target string) {
	if dir := spareOf(device); m.files[dir] != nil {
		m.moveBelow(target, dir)
	}
}
