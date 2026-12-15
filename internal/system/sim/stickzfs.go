package sim

import (
	"context"
	"encoding/json"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A simulated server that runs from a stick builds ZFS for its image as a
// real one does, in copies of the system where every program is simulated:
// what is written to such a copy ends up in its upper folder, and packed
// folders are mounted again with what was in them.

func init() {
	RegisterTransient("racksail-zfs-build", buildZFS)
	RegisterProgram("/usr/bin/cp", copyProgram)
	RegisterProgram("/usr/bin/dpkg-query", packagesProgram)
	RegisterProgram("/usr/bin/mksquashfs", packProgram)
	RegisterProgram("/usr/bin/tar", tarProgram)
	RegisterProgram("/usr/sbin/depmod", func(context.Context, *Machine, system.Command) (system.Output, error) { return system.Output{}, nil })
	RegisterProgram("/usr/sbin/modprobe", modprobeProgram)
}

// buildZFS does what apt and DKMS do in such a copy.
func buildZFS(_ context.Context, m *Machine, u TransientUnit) (system.Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	root, last := u.Property("RootDirectory"), u.Command[len(u.Command)-1]
	switch {
	case slices.Contains(u.Command, "autoinstall"):
		m.put(root+"/usr/lib/modules/"+last+"/updates/dkms/zfs.ko.xz", []byte("simulated ZFS for "+last+": "+u.Description+"\n"))
		if m.files[root+"/var/lib/dkms/mok.key"] == nil {
			m.put(root+"/var/lib/dkms/mok.key", []byte("simulated key\n"))
			m.put(root+"/var/lib/dkms/mok.pub", []byte("simulated certificate\n"))
		}
	case last == "zfsutils-linux":
		m.put(root+"/usr/sbin/zpool", []byte("simulated zpool\n"))
		m.mkdirs(root + "/usr/lib/modules/" + m.facts.Kernel)
	}
	m.changed()
	return system.Output{}, nil
}

// mkdirs makes a folder with those above it. The caller holds m.mu.
func (m *Machine) mkdirs(dir string) {
	for ; m.files[dir] == nil; dir = path.Dir(dir) {
		m.files[dir] = &node{mode: fs.ModeDir | 0o755, modTime: m.now()}
	}
}

// put writes a file. The caller holds m.mu.
func (m *Machine) put(name string, data []byte) {
	m.mkdirs(path.Dir(name))
	m.files[name] = &node{mode: 0o644, modTime: m.now(), data: data}
}

// moveBelow moves what is below a folder to another, as what was written to
// a mounted overlay is in its upper folder. The caller holds m.mu.
func (m *Machine) moveBelow(from, to string) {
	m.mkdirs(to)
	for p, n := range m.files {
		if rest, ok := strings.CutPrefix(p, from+"/"); ok {
			delete(m.files, p)
			m.files[path.Join(to, rest)] = n
		}
	}
}

// packProgram is mksquashfs.
func packProgram(_ context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	packed := map[string]string{}
	for p, n := range m.files {
		if rest, ok := strings.CutPrefix(p, cmd.Args[0]+"/"); ok && n.mode.IsRegular() {
			packed[rest] = string(n.data)
		}
	}
	data, err := json.Marshal(packed)
	if err != nil {
		return system.Output{}, err
	}
	m.put(cmd.Args[1], data)
	m.changed()
	return system.Output{}, nil
}

// unpack shows what packProgram packed where it is mounted. The caller
// holds m.mu.
func (m *Machine) unpack(file, dir string) {
	packed := map[string]string{}
	// The images' own layers only say what they stand for.
	if n := m.files[file]; n == nil || json.Unmarshal(n.data, &packed) != nil {
		return
	}
	for name, data := range packed {
		m.put(path.Join(dir, name), []byte(data))
	}
}

// copyProgram is cp -a with one folder or file and where it goes.
func copyProgram(_ context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) != 4 || cmd.Args[0] != "-a" || cmd.Args[1] != "--" || !strings.HasSuffix(cmd.Args[3], "/") {
		return exitWith(1, "cp: the simulated machine doesn't know %s", strings.Join(cmd.Args, " "))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	from, to := cmd.Args[2], path.Clean(cmd.Args[3])
	for _, p := range []string{from, to} {
		if m.files[p] == nil {
			return exitWith(1, "cp: cannot stat '%s': No such file or directory", p)
		}
	}
	copied := map[string]*node{}
	for p, n := range m.files {
		if isUnder(p, from) {
			copied[path.Join(to, strings.TrimPrefix(p, path.Dir(from)+"/"))] = n.clone()
		}
	}
	for p, n := range copied {
		m.files[p] = n
	}
	m.changed()
	return system.Output{}, nil
}

// tarProgram unpacks the kernel's headers.
func tarProgram(_ context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	opts, _ := splitArgs(cmd.Args)
	m.mu.Lock()
	defer m.mu.Unlock()
	file := m.files[opts["file"]]
	if file == nil {
		return exitWith(2, "tar: %s: Cannot open: No such file or directory", opts["file"])
	}
	m.put(opts["directory"]+"/linux-headers-simulated.deb", file.data)
	m.changed()
	return system.Output{}, nil
}

// packagesProgram is dpkg-query for the packages of a copy of the system.
func packagesProgram(_ context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cmd.Args[len(cmd.Args)-1] == system.ZFSModulePackage {
		return system.Output{Stdout: []byte(catalogEntry(system.ZFSModulePackage).version + "\n")}, nil
	}
	names := "zfsutils-linux\n"
	for name := range m.ofImage() {
		names += name + "\n"
	}
	return system.Output{Stdout: []byte(names)}, nil
}

// modprobeProgram loads a module, which Secure Boot may refuse.
func modprobeProgram(_ context.Context, m *Machine, cmd system.Command) (system.Output, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.Contains(cmd.Args, "zfs") && m.facts.Firmware.SecureBoot && (m.mok == nil || !m.mok.Enrolled) {
		return exitWith(1, "modprobe: ERROR: could not insert 'zfs': Key was rejected by service")
	}
	return system.Output{}, nil
}

// compiledZFS returns the ZFS module the image of a server that runs from a
// stick has in the place of its package. The caller holds m.mu.
func (m *Machine) compiledZFS() (system.Package, bool) {
	n := m.files[system.StickZFSFile]
	if n == nil {
		return system.Package{}, false
	}
	return system.Package{Name: system.ZFSModulePackage, Version: strings.TrimSpace(string(n.data)), Arch: "all"}, true
}

// startZFS gives the server what the ZFS layer of the image it starts has.
// The caller holds m.mu.
func (m *Machine) startZFS(st usb.State) {
	for _, name := range st.Layers {
		if strings.HasPrefix(name, usb.LayerZFS+"-") {
			m.unpack(path.Join(usb.StickDir, "layers", name), "/")
			m.packages["zfsutils-linux"] = catalogEntry("zfsutils-linux").pkg("zfsutils-linux", m.facts.Arch)
		}
	}
}
