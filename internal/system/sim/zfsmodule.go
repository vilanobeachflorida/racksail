package sim

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A simulated server that was installed to a disk gets ZFS as a real one
// does: its packages come from Debian's contrib, which its apt sources have
// to turn on, and DKMS compiles the module for each kernel whose headers
// are installed, when ZFS comes and when a kernel's headers come later. The
// module loads where it is compiled for the kernel that runs, and Secure
// Boot trusts the key it is signed with. A server that runs from a stick
// has ZFS in its image instead.

// debianSources are the sources Debian's installer leaves a server with.
const (
	debianSources     = system.AptSourceDir + "/debian.sources"
	debianSourcesData = `Types: deb
URIs: http://deb.debian.org/debian
Suites: trixie trixie-updates
Components: main non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg

Types: deb
URIs: http://security.debian.org/debian-security
Suites: trixie-security
Components: main non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
`
)

// FailZFSBuild has ZFS's module fail to compile for a kernel, as it does for
// one newer than ZFS knows, or compile again.
func (m *Machine) FailZFSBuild(kernel string, fails bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.zfsFails == nil {
		m.zfsFails = map[string]bool{}
	}
	m.zfsFails[kernel] = fails
}

// zfsCompiled reports whether ZFS's module is compiled for a kernel. A
// server that runs from a stick has it in its image. The caller holds m.mu.
func (m *Machine) zfsCompiled(kernel string) bool {
	if m.facts.Stick != nil {
		return true
	}
	dir := system.ZFSModuleDir(kernel)
	return m.files[dir+"/zfs.ko.xz"] != nil || m.files[dir+"/zfs.ko"] != nil
}

// zfsKernels lists the kernels installed and the one that runs, the oldest
// first, with whether ZFS's module is compiled for each. The caller holds
// m.mu.
func (m *Machine) zfsKernels() []system.ZFSKernel {
	releases := []string{m.facts.Kernel}
	for p := range m.files {
		if r, ok := strings.CutPrefix(p, "/boot/vmlinuz-"); ok && system.ValidKernel(r) && !slices.Contains(releases, r) {
			releases = append(releases, r)
		}
	}
	slices.SortFunc(releases, system.CompareKernels)
	out := make([]system.ZFSKernel, 0, len(releases))
	for _, r := range releases {
		out = append(out, system.ZFSKernel{Release: r, Module: m.zfsCompiled(r)})
	}
	return out
}

// dkms compiles ZFS's module for a kernel, as DKMS does once zfs-dkms and
// the kernel's headers are there, and makes the key it signs modules with
// the first time. It reports whether it compiled; it doesn't when the
// headers are missing, and fails as the compiler would for a kernel
// FailZFSBuild names, leaving what it said where DKMS does. The caller
// holds m.mu.
func (m *Machine) dkms(kernel string) (bool, error) {
	zfs, ok := m.packages[system.ZFSModulePackage]
	if !ok || m.facts.Stick != nil {
		return false, nil
	}
	if _, ok := m.packages["linux-headers-"+kernel]; !ok {
		return false, nil
	}
	if m.zfsFails[kernel] {
		m.put(path.Join(system.DKMSDir, "zfs", strings.Split(zfs.Version, "-")[0], "build/make.log"),
			[]byte("simulated compiler: error: the kernel "+kernel+" is newer than ZFS knows\n"))
		return false, fmt.Errorf("dkms: Error! Bad return status for module build on kernel: %s (%s): exit status 2", kernel, m.facts.Arch)
	}
	m.put(system.ZFSModuleDir(kernel)+"/zfs.ko.xz", []byte("simulated ZFS "+zfs.Version+" for "+kernel+"\n"))
	if m.files[system.DKMSDir+"/mok.key"] == nil {
		m.put(system.DKMSDir+"/mok.key", []byte("simulated key\n"))
		m.put(system.DKMSDir+"/mok.pub", []byte("simulated certificate\n"))
	}
	return true, nil
}

// dkmsInstalled does what DKMS's hooks do once packages are installed:
// installing zfs-dkms compiles the module for the kernel that runs and the
// newest one installed, and the headers of a kernel compile it for that
// one. A module that fails to compile fails the installation, as dpkg
// fails a package whose scripts fail, though the package's files stay. The
// caller holds m.mu.
func (m *Machine) dkmsInstalled(added []system.Package) error {
	var kernels []string
	for _, p := range added {
		if p.Name == system.ZFSModulePackage {
			kernels = append(kernels, m.facts.Kernel, m.newestKernel())
		} else if release, ok := headersOf(p.Name); ok {
			kernels = append(kernels, release)
		}
	}
	for _, k := range slices.Compact(kernels) {
		if k == "" {
			continue
		}
		if _, err := m.dkms(k); err != nil {
			return fmt.Errorf("installing packages: exit status 100: %v; consult %s/zfs/*/build/make.log for more information: %w", err, system.DKMSDir, system.ErrInvalid)
		}
	}
	return nil
}

func (z simZFS) Build(ctx context.Context, kernel string) error {
	m := z.m
	if !system.ValidKernel(kernel) {
		return fmt.Errorf("kernel %q: %w", kernel, system.ErrInvalid)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	if err := m.record("zfs", "build", kernel); err != nil {
		m.mu.Unlock()
		return err
	}
	_, headers := m.packages["linux-headers-"+kernel]
	_, installed := m.packages[system.ZFSModulePackage]
	compiled, err := m.dkms(kernel)
	m.changed()
	m.mu.Unlock()
	switch {
	case !installed:
		return fmt.Errorf("compiling ZFS for the kernel %s: dkms has no ZFS to compile: %w", kernel, system.ErrNotFound)
	case !headers:
		return fmt.Errorf("compiling ZFS for the kernel %s: Error! Your kernel headers for kernel %s cannot be found: %w", kernel, kernel, system.ErrNotFound)
	case err != nil:
		if kept, _ := system.KeepZFSBuildLog(ctx, simFiles{m}); kept {
			return fmt.Errorf("compiling ZFS for the kernel %s: %w; %s has what the compiler said", kernel, err, system.ZFSBuildLog)
		}
		return err
	case !compiled:
		return fmt.Errorf("compiling ZFS for the kernel %s: DKMS compiled no ZFS module for it", kernel)
	}
	return nil
}

func (z simZFS) Load(ctx context.Context) error {
	m := z.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("zfs", "load", ""); err != nil {
		return err
	}
	switch {
	case !m.zfsCompiled(m.facts.Kernel):
		return fmt.Errorf("loading the ZFS module: modprobe: FATAL: Module zfs not found in directory /lib/modules/%s: %w", m.facts.Kernel, system.ErrNotFound)
	case m.facts.Firmware.SecureBoot && (m.mok == nil || !m.mok.Enrolled):
		return fmt.Errorf("loading the ZFS module: modprobe: ERROR: could not insert 'zfs': Key was rejected by service: %w", system.ErrInvalid)
	}
	return nil
}

// contribFor reports whether apt would install a package from Debian's
// contrib: one of the server's sources has it, and no pin keeps the
// package out. Of the pins, it reads the entries that name packages, the
// first of which apt goes by, and that are for contrib. The caller holds
// m.mu.
func (m *Machine) contribFor(name, source string) bool {
	var entries []system.AptEntry
	for _, f := range m.aptFiles(system.AptSourcesList, system.AptSourceDir, ".list", ".sources") {
		entries = append(entries, system.ParseAptSources(f, m.files[f].data)...)
	}
	if !system.ContribOn(entries, m.facts.OS.VersionCodename) {
		return false
	}
	for _, f := range m.aptFiles("/etc/apt/preferences", system.AptPrefsDir, ".pref") {
		for _, pin := range parsePins(string(m.files[f].data)) {
			if pin.pkg != "*" && strings.Contains(pin.pin, "c=contrib") && pinNames(pin.pkg, name, source) {
				return pin.priority >= 0
			}
		}
	}
	return true
}

// aptFiles lists the files apt reads in order: one on its own, then those
// of a folder with one of the endings. The caller holds m.mu.
func (m *Machine) aptFiles(single, dir string, endings ...string) []string {
	var out []string
	for p, n := range m.files {
		if path.Dir(p) == dir && n.mode.IsRegular() && slices.ContainsFunc(endings, func(e string) bool { return strings.HasSuffix(p, e) }) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	if n := m.files[single]; n != nil && n.mode.IsRegular() {
		out = append([]string{single}, out...)
	}
	return out
}

// aptPin is an entry of apt's preferences.
type aptPin struct {
	pkg, pin string
	priority int
}

// parsePins reads the entries of a preferences file.
func parsePins(data string) []aptPin {
	var out []aptPin
	for _, stanza := range strings.Split(data, "\n\n") {
		var p aptPin
		for line := range strings.Lines(stanza) {
			key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
			if !ok || strings.HasPrefix(key, "#") {
				continue
			}
			switch value = strings.TrimSpace(value); strings.ToLower(key) {
			case "package":
				p.pkg = value
			case "pin":
				p.pin = value
			case "pin-priority":
				p.priority, _ = strconv.Atoi(value)
			}
		}
		if p.pkg != "" {
			out = append(out, p)
		}
	}
	return out
}

// pinNames reports whether the packages an entry names, by name, by a
// pattern or by their source package, take in a package.
func pinNames(names, name, source string) bool {
	for _, n := range strings.Fields(names) {
		switch {
		case strings.HasPrefix(n, "src:"):
			if strings.TrimPrefix(n, "src:") == source {
				return true
			}
		case len(n) > 2 && strings.HasPrefix(n, "/") && strings.HasSuffix(n, "/"):
			if re, err := regexp.Compile(n[1 : len(n)-1]); err == nil && re.MatchString(name) {
				return true
			}
		case strings.ContainsAny(n, "*?["):
			if ok, _ := path.Match(n, name); ok {
				return true
			}
		case n == name:
			return true
		}
	}
	return false
}
