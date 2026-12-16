package usb

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const testKernel = "6.12.57+deb13-amd64"

// pack stands in for mksquashfs: the files of a folder by their names.
func (m *machine) pack(dir, file string) error {
	files := map[string]string{}
	err := filepath.WalkDir(m.path(dir), func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(m.path(dir), name)
		data, err := os.ReadFile(name)
		files[rel] = string(data)
		return err
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(files)
	m.write(file, string(data))
	return err
}

// packed returns what pack put in a file.
func (m *machine) packed(file string) map[string]string {
	files := map[string]string{}
	if json.Unmarshal([]byte(m.read(file)), &files) != nil {
		files["what"] = m.read(file)
	}
	return files
}

// unpack returns a folder with what is in such a file.
func (m *machine) unpack(file string) string {
	dir := "/unpacked" + file
	if err := os.RemoveAll(m.path(dir)); err != nil {
		m.t.Fatal(err)
	}
	for name, data := range m.packed(file) {
		m.write(path.Join(dir, name), data)
	}
	return dir
}

// memory is how much of a machine's memory is free.
type memory int64

func (free memory) System(context.Context) (system.SystemMetrics, error) {
	return system.SystemMetrics{CPUs: 16, Memory: system.MemoryStats{TotalBytes: 8 << 30, AvailableBytes: int64(free)}}, nil
}

func (memory) Units(context.Context, ...string) ([]system.UnitMetrics, error) { return nil, nil }

// roomy has the same room on every mount.
type roomy struct {
	system.Mounts
	m    *machine
	free int64
}

func (r roomy) Usage(context.Context, string) (system.FSUsage, error) {
	return system.FSUsage{FreeBytes: r.free}, nil
}

// The folder with a server's data is a link on this machine, and nothing is
// mounted below links.
func (r roomy) Mount(ctx context.Context, mt system.Mount) error {
	if !strings.HasPrefix(mt.Target, DataDir+"/") {
		return r.Mounts.Mount(ctx, mt)
	}
	_, err := r.m.Run(ctx, system.Command{Path: progMount, Args: []string{"-t", mt.FSType, "-o", strings.Join(mt.Options, ","), "--", mt.Source, mt.Target}})
	return err
}

func (r roomy) Unmount(ctx context.Context, target string) error {
	_, err := r.m.Run(ctx, system.Command{Path: "/usr/bin/umount", Args: []string{"--", target}})
	return err
}

func (m *machine) room(bytes int64) {
	was, ok := m.sys.Mounts.(roomy)
	if !ok {
		was = roomy{Mounts: m.sys.Mounts, m: m}
	}
	was.free = bytes
	m.sys.Mounts = was
}

// compiles gives a machine what builds ZFS, and the room and memory for it.
// Each build gets a key of its own, unless the server has one.
func (m *machine) compiles() {
	m.room(20 << 30)
	m.sys.Metrics = memory(2200 << 20)
	m.write("/usr/lib/modules/"+testKernel+"/modules.builtin", "")
	m.write(system.StickPackagesFile, "libc6\nsamba\n")
	m.reply = func(line string) (string, error) {
		f := strings.Fields(line)
		option := func(name string) string {
			for _, a := range f {
				if v, ok := strings.CutPrefix(a, name+"="); ok {
					return v
				}
			}
			return ""
		}
		switch f[0] {
		case progMksquashfs:
			return "", m.pack(f[1], f[2])
		case progTar:
			m.write(option("--directory")+"/linux-headers.deb", m.read(option("--file")))
		case progDepmod:
			m.write(option("--basedir")+"/usr/lib/modules/"+f[len(f)-1]+"/modules.dep", "all of them")
		case progDpkgQuery:
			if f[len(f)-1] == system.ZFSModulePackage {
				return "2.3.2-2\n", nil
			}
			return "zfsutils-linux\nsamba\nlibc6\nlibc6\n", nil
		case progSystemdRun:
			root := ""
			for _, a := range f {
				if v, ok := strings.CutPrefix(a, "--property=RootDirectory="); ok {
					root = v
				}
			}
			_, cmd, _ := strings.Cut(line, " -- ")
			switch {
			case strings.HasPrefix(cmd, progDkms+" autoinstall -k "):
				if !m.there(root + dkmsDir + "/mok.key") {
					m.write(root+dkmsDir+"/mok.key", "a new key")
					m.write(root+dkmsDir+"/mok.pub", "its other half")
				}
				kernel := f[len(f)-1]
				m.write(root+modulesDir(kernel)+"/dkms/zfs.ko.xz", "ZFS for "+kernel+" with the "+m.read(root+"/var/cache/apt/archives/linux-headers.deb")+", signed with "+m.read(root+dkmsDir+"/mok.key"))
			case strings.HasSuffix(cmd, " "+zfsPrograms):
				m.write(root+"/usr/sbin/zpool", "zpool")
				// The system below doesn't show here.
				if err := os.MkdirAll(m.path(root+"/usr/lib/modules/"+testKernel), 0o755); err != nil {
					return "", err
				}
				for _, dir := range notInLayer {
					m.write(root+dir+"/zfs", "not for other servers")
				}
			}
		}
		return "", nil
	}
}

// cleanAfter checks that nothing is left of a build.
func (m *machine) cleanAfter(dir string) {
	m.t.Helper()
	if m.there(dir) {
		m.t.Errorf("a build left %q", m.list(dir))
	}
	for target := range m.mounted {
		if strings.HasPrefix(target, dir) {
			m.t.Errorf("a build left %s mounted", target)
		}
	}
}

func (m *machine) state() State {
	m.t.Helper()
	st, _, err := ReadState(m.t.Context(), m.sys.Files)
	if err != nil {
		m.t.Fatal(err)
	}
	return st
}

func TestAddZFS(t *testing.T) {
	m := updated(t)
	m.compiles()
	// The image before has the same Debian system, and the next one another.
	same := download(t, m, "/srv/same", "1.2.4+20261215", "debian", "racksail 1.2.4")
	s, _ := m.stick()
	if err := s.PutImage(t.Context(), same, "/srv/same"); err != nil {
		t.Fatal(err)
	}
	var said []string
	say := func(s string) { said = append(said, s) }
	if err := AddZFS(t.Context(), m.sys, say); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(m.ran, "\n"))
	}
	i, on := m.images("1.2.3+20261215")
	l, ok := i.Layer(LayerZFS)
	if !ok || len(i.Layers) != 3 || i.Layers[2] != l || on.Trial.Trying != "1.2.4+20261215" || on.Choice.Image != "1.2.3+20261215" {
		t.Fatalf("the stick holds %+v, %+v", i, on)
	}
	if other, _ := m.images("1.2.4+20261215"); other.Layers[2] != l {
		t.Errorf("the image with the same Debian system has %+v", other.Layers)
	}
	if got := m.read(testDevice + "/images/1.2.4+20261215/layers"); !strings.Contains(got, l.Name()) {
		t.Errorf("the boot script reads %q", got)
	}
	module := "ZFS for 6.12.57+deb13-amd64 with the headers, signed with a new key"
	got := m.packed(testDevice + "/layers/" + l.Name())
	want := map[string]string{
		"usr/sbin/zpool": "zpool", "usr/lib/modules/6.12.57+deb13-amd64/updates/dkms/zfs.ko.xz": module,
		"usr/lib/modules/6.12.57+deb13-amd64/modules.dep": "all of them",
		"usr/share/racksail/zfs-dkms":                     "2.3.2-2\n", "usr/share/racksail/image-packages": "libc6\nsamba\nzfsutils-linux\n",
	}
	for name, data := range want {
		if got[name] != data {
			t.Errorf("the layer has %s = %q, not %q", name, got[name], data)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the layer has %d files: %v", len(got), got)
	}

	// The running system has it too, and the key is with its data.
	st := m.state()
	if !st.Has(LayerZFS) || len(st.Layers) != 3 || m.read(modulesDir(testKernel)+"/dkms/zfs.ko.xz") != module || m.read(system.StickZFSFile) != "2.3.2-2\n" ||
		!slices.Contains(m.ran, progModprobe+" zfs") || m.read(dkmsDir+"/mok.key") != "a new key" {
		t.Errorf("the server is %+v", st)
	}
	if info, err := os.Stat(m.path(dkmsDir + "/mok.key")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the key is %v, %v", info, err)
	}
	m.cleanAfter(DataDir + "/zfs")
	compiled := func() int {
		return len(slices.DeleteFunc(slices.Clone(m.ran), func(line string) bool { return !strings.Contains(line, progDkms+" autoinstall") }))
	}
	if compiled() != 1 {
		t.Errorf("it compiled %d times:\n%s", compiled(), strings.Join(m.ran, "\n"))
	}
	// What ran in the copy makes way for the server's own work.
	i2 := slices.IndexFunc(m.ran, func(line string) bool { return strings.Contains(line, " "+system.ZFSModulePackage) })
	for _, want := range []string{"RootDirectory=/run/racksail-usb/data/zfs/compile/root ", "--nice=10", "OOMScoreAdjust=1000", "CPUAffinity=0-7 "} {
		if !strings.Contains(m.ran[i2], want) {
			t.Errorf("%q isn't in %s", want, m.ran[i2])
		}
	}

	// Once the stick has it, the rest is done without the compiler.
	if err := os.RemoveAll(m.path(modulesDir(testKernel))); err != nil {
		t.Fatal(err)
	}
	if err := AddZFS(t.Context(), m.sys, say); err != nil || compiled() != 1 || m.read(modulesDir(testKernel)+"/dkms/zfs.ko.xz") != module || len(m.state().Layers) != 3 {
		t.Errorf("a second time it compiled %d times, %v", compiled(), err)
	}
	if len(said) == 0 {
		t.Error("it doesn't say what it does")
	}
	// The next start loads it before the panel looks for pools.
	m, st = m.powerOn()
	if !st.Has(LayerZFS) || !slices.Contains(m.ran, progModprobe+" zfs") {
		t.Errorf("the next start is %+v", st)
	}
}

// A server without a pool for its data compiles in memory, and keeps its
// key on the stick until it has one.
func TestAddZFSWithoutAPool(t *testing.T) {
	m := newServer(t, nil)
	m.withStick()
	m.started(testImage("1.2.3+20261215", "debian"))
	if st := begin(t, m, "1.2.3+20261215", 0); st.Phase != PhaseNew {
		t.Fatalf("a new server is %+v", st)
	}
	m.compiles()
	m.sys.Metrics = memory(1600 << 20)
	if err := AddZFS(t.Context(), m.sys, func(string) {}); err == nil || !strings.Contains(err.Error(), "takes 1664 MB of it, and 1600 MB are free; give the server's data a pool of another kind first") {
		t.Errorf("with too little memory it says %v", err)
	}
	m.sys.Metrics = memory(2200 << 20)
	if err := AddZFS(t.Context(), m.sys, func(string) {}); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(m.ran, "\n"))
	}
	i, _ := m.images("1.2.3+20261215")
	l, _ := i.Layer(LayerZFS)
	if got := m.packed(testDevice + "/layers/" + l.Name()); got["var/lib/dkms/mok.key"] != "a new key" || got["var/lib/dkms/mok.pub"] != "its other half" {
		t.Errorf("the layer has %v", got)
	}
	m.cleanAfter(RunDir + "/zfs")
	if !slices.ContainsFunc(m.ran, func(line string) bool {
		return strings.Contains(line, "size=1536m,mode=0700 -- racksail-zfs /run/racksail-usb/zfs")
	}) {
		t.Errorf("it didn't build in memory:\n%s", strings.Join(m.ran, "\n"))
	}
}

// Two pools that need ZFS at the same time have it compiled once.
func TestAddZFSOnce(t *testing.T) {
	m := updated(t)
	m.compiles()
	first, going := true, make(chan struct{})
	say := func(string) {
		if first {
			first = false
			close(going)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := AddZFS(t.Context(), m.sys, say); err != nil {
			t.Errorf("the first: %v", err)
		}
	})
	wg.Go(func() {
		<-going
		if err := AddZFS(t.Context(), m.sys, func(string) {}); err != nil {
			t.Errorf("the second: %v", err)
		}
	})
	wg.Wait()
	compiled := 0
	for _, line := range m.ran {
		if strings.Contains(line, progDkms+" autoinstall") {
			compiled++
		}
	}
	if compiled != 1 || !m.state().Has(LayerZFS) {
		t.Errorf("it compiled %d times, and the server is %+v", compiled, m.state())
	}
}

func TestAddZFSFails(t *testing.T) {
	m := updated(t)
	m.compiles()
	add := func() error { return AddZFS(t.Context(), m.sys, func(string) {}) }
	same := func(when string) {
		t.Helper()
		m.cleanAfter(DataDir + "/zfs")
		i, on := m.images("1.2.3+20261215")
		if st := m.state(); len(i.Layers) != 2 || len(on.layers) != 2 || st.Has(LayerZFS) || m.there(system.StickZFSFile) {
			t.Errorf("%s the stick has %+v, and the server is %+v", when, i, st)
		}
	}
	m.room(1 << 30)
	if err := add(); err == nil || !strings.Contains(err.Error(), "the pool tank") {
		t.Errorf("without room on the pool it says %v", err)
	}
	same("without room")

	// The compiler's last words outlive the copy it ran in.
	m.room(20 << 30)
	m.fail = func(line string) error {
		if strings.Contains(line, progDkms+" autoinstall") {
			m.write(DataDir+"/zfs/compile/root"+dkmsDir+"/zfs/2.3.2/build/make.log", "error: no such thing")
			return errors.New("exit status 11")
		}
		return nil
	}
	if err := add(); err == nil || !strings.Contains(err.Error(), "exit status 11; "+ZFSLog) || m.read(ZFSLog) != "error: no such thing" {
		t.Errorf("when the compiler fails it says %v", err)
	}
	same("after the compiler failed")
	if m.there(dkmsDir + "/mok.key") {
		t.Error("a build that failed left a key")
	}

	// A build that was cut off is cleared away first.
	m.fail = nil
	m.write(DataDir+"/zfs/compile/changes/usr/bin/gcc", "gcc")
	if err := os.MkdirAll(m.path(DataDir+"/zfs/compile/root"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.sys.Mounts.Mount(t.Context(), system.Mount{Source: "overlay", Target: DataDir + "/zfs/compile/root", FSType: "overlay", Options: []string{"lowerdir=/usr", "upperdir=" + DataDir + "/zfs/compile/changes", "workdir=/tmp"}}); err != nil {
		t.Fatal(err)
	}
	if err := add(); err != nil {
		t.Errorf("after a build that was cut off it says %v", err)
	}
	m.cleanAfter(DataDir + "/zfs")

	// Nothing is built while the image may have to go again.
	m = updated(t)
	m.compiles()
	m.newImage("1.3.0+20261222")
	m, _ = m.powerOn()
	if err := AddZFS(t.Context(), m.sys, func(string) {}); err == nil || !strings.Contains(err.Error(), "still trying") {
		t.Errorf("during a trial it says %v", err)
	}
}

// An image for a server with ZFS gets it before the server starts it.
func TestOfferOnAServerWithZFS(t *testing.T) {
	m := updated(t)
	m.compiles()
	if err := AddZFS(t.Context(), m.sys, func(string) {}); err != nil {
		t.Fatal(err)
	}
	i, _ := m.images("1.2.3+20261215")
	was, _ := i.Layer(LayerZFS)
	offer := func(version, debian string) (Layer, bool) {
		t.Helper()
		m.ran = nil
		i := download(t, m, "/srv/offer", version, debian, "racksail "+RacksailVersion(version))
		// What the stick has already isn't downloaded.
		for _, l := range i.Layers {
			if m.there(testDevice + "/layers/" + l.Name()) {
				if err := os.Remove(m.path("/srv/offer/" + l.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := Offer(t.Context(), m.sys, i, "/srv/offer", func(string) {}); err != nil {
			t.Fatalf("%v\n%s", err, strings.Join(m.ran, "\n"))
		}
		on, _ := m.images(version)
		l, ok := on.Layer(LayerZFS)
		if !ok {
			t.Fatalf("the image %s has no ZFS: %+v", version, on)
		}
		m.cleanAfter(DataDir + "/zfs")
		return l, slices.ContainsFunc(m.ran, func(line string) bool { return strings.Contains(line, progDkms+" autoinstall") })
	}
	// A new Racksail changes nothing for the module.
	if l, compiled := offer("1.2.4+20261215", "debian"); compiled || l != was {
		t.Errorf("for another Racksail it compiled %v, and the image has %+v", compiled, l)
	}
	l, compiled := offer("1.3.0+20261222", "debian fixed")
	module := m.packed(testDevice + "/layers/" + l.Name())["usr/lib/modules/6.12.57+deb13-amd64/updates/dkms/zfs.ko.xz"]
	if !compiled || l == was || module != "ZFS for 6.12.57+deb13-amd64 with the headers of debian fixed, signed with a new key" {
		t.Errorf("for another Debian it compiled %v, and the module is %q", compiled, module)
	}
	// What runs stays as it is until the restart.
	if st := m.state(); !slices.Contains(st.Layers, was.Name()) || slices.Contains(st.Layers, l.Name()) {
		t.Errorf("the server is %+v", st)
	}
	// An image that can't be built isn't offered.
	m.fail = func(line string) error {
		if strings.Contains(line, progDkms+" autoinstall") {
			return errors.New("exit status 11")
		}
		return nil
	}
	err := Offer(t.Context(), m.sys, download(t, m, "/srv/offer", "1.4.0+20261229", "debian fixed again", "racksail 1.4.0"), "/srv/offer", func(string) {})
	if _, on := m.stick(); err == nil || on.Trial.Trying != "1.3.0+20261222" || len(on.Images) != 3 {
		t.Errorf("an image without its module: %v, and the stick has %+v", err, on)
	}
}

// A server with its data on a ZFS pool needs ZFS in every image it starts.
func TestImageWithoutZFS(t *testing.T) {
	m := updated(t)
	m.newImage("1.3.0+20261222")
	m, _ = m.powerOn()
	if err := ProveImage(t.Context(), m.sys); err != nil {
		t.Fatal(err)
	}
	st := m.state()
	st.Pool = &Pool{Name: "tank", Type: PoolZFS, FSType: "zfs", UUID: "12345678901234567890"}
	if err := writeState(t.Context(), m.sys.Files, st); err != nil {
		t.Fatal(err)
	}
	if _, err := GoBack(t.Context(), m.sys); !errors.Is(err, ErrNoZFS) || !strings.Contains(err.Error(), "1.2.3+20261215") {
		t.Errorf("going back to an image without ZFS: %v", err)
	}
	if _, on := m.stick(); on.Choice.Image != "1.3.0+20261222" {
		t.Errorf("the stick starts %+v", on.Choice)
	}

	m = newServer(t, &Config{Admin: "admin", Pool: st.Pool})
	if st, err := Start(t.Context(), m.sys, testCmdline, 0, func(string) {}); !errors.Is(err, ErrNoZFS) || st.Phase != PhaseWaiting || !strings.Contains(st.Problem, ErrNoZFS.Error()) {
		t.Errorf("a server that can't read its pool starts as %+v, %v", st, err)
	}
}
