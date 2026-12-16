package usb

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Debian has ZFS as source code only, which each server compiles for its
// own kernel. A server that runs from a stick does so once for every Debian
// system it gets, in a copy of that system on its data pool: in the running
// one, the compiler and what it needs would take 700 MB of memory. What
// comes of it, the module and ZFS's programs, is a layer of the image on
// the stick, so that every later start has it.
//
// The module is signed with a key of the server's own, which someone
// enrolls once where Secure Boot is on, as on a server that was installed
// to a disk.

const (
	progDepmod     = "/usr/sbin/depmod"
	progDpkgQuery  = "/usr/bin/dpkg-query"
	progSystemdRun = "/usr/bin/systemd-run"
	progTar        = "/usr/bin/tar"

	// These run in the copy.
	progAptGet = "/usr/bin/apt-get"
	progDkms   = "/usr/sbin/dkms"
)

// zfsPrograms is the package with what manages pools.
const zfsPrograms = "zfsutils-linux"

// zfsUnit is the unit whose processes build ZFS.
const zfsUnit = "racksail-zfs-build.service"

// ZFSLog has what the compiler said when it failed.
const ZFSLog = "/var/log/racksail-zfs-build.log"

// What a build may take of the data pool, or of the memory of a server that
// has no pool for its data yet, what it needs of that memory, and what each
// process of the compiler takes beside it. ZFS 2.3.9 took 1091 MB.
const (
	zfsSpace  = 1536 << 20
	zfsMemory = 1152 << 20
	zfsJob    = 256 << 20
)

// zfsBuild makes the ZFS layer of one image.
type zfsBuild struct {
	sys   *system.Backend
	stick *Stick
	st    State
	// image is what ZFS is built for, and from the folder with those of its
	// files that the stick lacks.
	image Image
	from  string
	// dir is what the build works in, for as long as it lasts.
	dir string
	// jobs is how many processes compile at once.
	jobs int
	log  func(string)
}

func newZFSBuild(sys *system.Backend, stick *Stick, st State, image Image, from string, log func(string)) *zfsBuild {
	b := &zfsBuild{sys: sys, stick: stick, st: st, image: image, from: from, dir: DataDir + "/zfs", jobs: 1, log: log}
	if st.Phase != PhaseReady {
		b.dir = RunDir + "/zfs"
	}
	return b
}

// AddZFS gives a server that runs from a stick ZFS: the image it runs gets
// it on the stick, and so does the running system.
func AddZFS(ctx context.Context, sys *system.Backend, log func(string)) error {
	st, ok, err := ReadState(ctx, sys.Files)
	switch {
	case err != nil:
		return err
	case !ok:
		return errors.New("this server doesn't run from a USB stick")
	case st.Phase == PhaseWaiting:
		return ErrNoData
	case st.Trial:
		return fmt.Errorf("the server is still trying the image %s", st.Image)
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	b := newZFSBuild(sys, stick, st, Image{}, "", log)
	return b.within(ctx, func() error {
		// Several pools may ask at once, and then the stick has it once
		// their turn comes.
		st, _, err := ReadState(ctx, sys.Files)
		if err != nil {
			return err
		}
		on, err := stick.Read(ctx)
		if err != nil {
			return err
		}
		image, ok := on.Image(st.Image)
		if !ok {
			return fmt.Errorf("image %s on the stick: %w", st.Image, system.ErrNotFound)
		}
		b.st, b.image = st, image
		// The stick may have it already, when the rest failed the last time.
		l, ok := image.Layer(LayerZFS)
		if ok {
			err = stick.take(ctx, l.file(), path.Join(b.dir, l.Name()))
		} else if l, err = b.build(ctx); err == nil {
			log("writing ZFS to the stick")
			err = stick.addZFS(ctx, image, l, b.dir)
		}
		if err != nil {
			return err
		}
		if err := b.load(ctx, l); err != nil {
			return fmt.Errorf("giving the running system ZFS: %w", err)
		}
		if !slices.Contains(st.Layers, l.Name()) {
			st.Layers = append(st.Layers, l.Name())
		}
		return writeState(ctx, sys.Files, st)
	})
}

// withZFS gives an image ZFS when the server uses it, and has put write it
// to the stick, with the folders its files are in.
func withZFS(ctx context.Context, sys *system.Backend, stick *Stick, st State, i Image, from string, log func(string), put func(Image, ...string) error) error {
	on, err := stick.Read(ctx)
	if err != nil {
		return err
	}
	running, _ := on.Image(st.Image)
	if _, uses := running.Layer(LayerZFS); !uses {
		return put(i, from)
	}
	if _, has := i.Layer(LayerZFS); has {
		return put(i, from)
	}
	for _, have := range on.Images {
		l, ok := have.Layer(LayerZFS)
		// One that makes room for the image is as good as gone.
		if ok && sameSystem(have, i) && !slices.Contains(on.Lacks(i.With(l)), l.file()) {
			return put(i.With(l), from)
		}
	}
	b := newZFSBuild(sys, stick, st, i, from, log)
	return b.within(ctx, func() error {
		l, err := b.build(ctx)
		if err != nil {
			return err
		}
		return put(i.With(l), from, b.dir)
	})
}

// sameSystem reports whether two images have the same Debian system, so
// that one's ZFS works in the other.
func sameSystem(a, b Image) bool {
	for _, kind := range []string{LayerDebian, LayerFirmware} {
		of, _ := a.Layer(kind)
		if l, _ := b.Layer(kind); l != of {
			return false
		}
	}
	return a.Kernel == b.Kernel
}

// CompilesZFS reports whether a server has to compile ZFS for an image
// before it can start from it: the server uses ZFS, and the image has
// another Debian system than the one that runs.
func CompilesZFS(st State, i Image) bool {
	if _, has := i.Layer(LayerZFS); has || !st.Has(LayerZFS) {
		return false
	}
	for _, kind := range []string{LayerDebian, LayerFirmware} {
		if l, has := i.Layer(kind); has != st.Has(kind) || has && !slices.Contains(st.Layers, l.Name()) {
			return true
		}
	}
	return false
}

// file is the layer as a file among those of an image.
func (l Layer) file() File { return File{Name: l.Name(), SHA256: l.SHA256, Size: l.Size} }

// within runs do with an empty folder to work in, for one build at a time.
func (b *zfsBuild) within(ctx context.Context, do func() error) error {
	lock := ""
	if b.stick.lock != "" {
		lock = path.Join(path.Dir(b.stick.lock), "zfs.lock")
	}
	return locked(ctx, b.sys, lock, "another build of ZFS", func() error {
		if err := b.clear(ctx); err != nil {
			return fmt.Errorf("clearing what an earlier build of ZFS left: %w", err)
		}
		if err := mkdirAll(ctx, b.sys.Files, b.dir); err != nil {
			return err
		}
		defer func() {
			if err := b.clear(context.WithoutCancel(ctx)); err != nil {
				b.log("clearing what the build of ZFS used: " + err.Error())
			}
		}()
		if b.st.Phase != PhaseReady {
			if err := b.sys.Mounts.Mount(ctx, system.Mount{Source: "racksail-zfs", Target: b.dir, FSType: "tmpfs", Options: []string{fmt.Sprintf("size=%dm", zfsSpace>>20), "mode=0700"}}); err != nil {
				return err
			}
		}
		return do()
	})
}

// clear ends a build, also one that was cut off.
func (b *zfsBuild) clear(ctx context.Context) error {
	if _, err := b.sys.Files.Stat(ctx, b.dir); errors.Is(err, system.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	// Most of the time there is no such unit any more, which is an error.
	_, _ = run(ctx, b.sys, progSystemctl, "stop", "--", zfsUnit)
	mounts, err := b.sys.Mounts.List(ctx)
	if err != nil {
		return err
	}
	for _, m := range slices.Backward(mounts) {
		if m.Target == b.dir || strings.HasPrefix(m.Target, b.dir+"/") {
			if err := b.sys.Mounts.Unmount(ctx, m.Target); err != nil {
				return err
			}
		}
	}
	return removeAll(ctx, b.sys.Files, b.dir)
}

// room checks that there is enough of it for a build, and decides how many
// processes may compile at once.
func (b *zfsBuild) room(ctx context.Context) error {
	now, err := b.sys.Metrics.System(ctx)
	if err != nil {
		return fmt.Errorf("reading how much memory is free: %w", err)
	}
	free := now.Memory.AvailableBytes
	if b.st.Phase == PhaseReady {
		u, err := b.sys.Mounts.Usage(ctx, DataDir)
		if err != nil {
			return err
		}
		if u.FreeBytes < zfsSpace {
			return fmt.Errorf("ZFS is compiled on the pool %s, which takes %d MB, and it has %d MB free", b.st.Pool.Name, zfsSpace>>20, u.FreeBytes>>20)
		}
	} else if free -= zfsMemory; free < 2*zfsJob {
		return fmt.Errorf("without a pool for the server's data, ZFS is compiled in memory, which takes %d MB of it, and %d MB are free; give the server's data a pool of another kind first",
			(zfsMemory+2*zfsJob)>>20, (free+zfsMemory)>>20)
	}
	b.jobs = max(min(int(free/zfsJob), now.CPUs), 1)
	return nil
}

// build compiles ZFS for the image and packs it as a layer, which it leaves
// in the build's folder under the layer's name.
func (b *zfsBuild) build(ctx context.Context) (Layer, error) {
	if err := b.room(ctx); err != nil {
		return Layer{}, err
	}
	lower, err := b.layers(ctx)
	if err != nil {
		return Layer{}, err
	}
	compiled, err := b.compile(ctx, lower)
	if err != nil {
		return Layer{}, fmt.Errorf("compiling ZFS for the kernel %s: %w", b.image.Kernel, err)
	}
	changes, err := b.assemble(ctx, lower, compiled)
	if err != nil {
		return Layer{}, fmt.Errorf("making ZFS part of the image: %w", err)
	}
	packed := path.Join(b.dir, LayerZFS+".squashfs")
	if _, err := run(ctx, b.sys, progMksquashfs, append([]string{changes, packed}, squashOptions...)...); err != nil {
		return Layer{}, fmt.Errorf("packing ZFS for the stick: %w", err)
	}
	sum, size, err := sumFile(ctx, b.sys.Files, packed)
	if err != nil {
		return Layer{}, err
	}
	l := Layer{Kind: LayerZFS, SHA256: sum, Size: size}
	return l, b.sys.Files.Rename(ctx, packed, path.Join(b.dir, l.Name()))
}

// layers returns where the layers of the image that ZFS is built on are
// mounted, the uppermost first: those of Debian. Racksail's isn't one of
// them, so that each can change without the other.
func (b *zfsBuild) layers(ctx context.Context) ([]string, error) {
	var out []string
	for _, l := range slices.Backward(b.image.Layers) {
		if l.Kind == LayerRacksail || l.Kind == LayerZFS {
			continue
		}
		// Those of the running system are mounted for as long as it runs.
		at := path.Join(RunDir, layersDir, l.Name())
		if !slices.Contains(b.st.Layers, l.Name()) {
			file, err := b.file(ctx, l.file())
			if err != nil {
				return nil, err
			}
			at = path.Join(b.dir, layersDir, l.Kind)
			if err := b.mountLayer(ctx, file, at); err != nil {
				return nil, err
			}
		}
		out = append(out, at)
	}
	return out, nil
}

func (b *zfsBuild) mountLayer(ctx context.Context, file, at string) error {
	if err := mkdirAll(ctx, b.sys.Files, at); err != nil {
		return err
	}
	return b.sys.Mounts.Mount(ctx, system.Mount{Source: file, Target: at, FSType: "squashfs", Options: []string{"ro", "loop", "nodev", "nosuid"}})
}

// file returns where a file of the image is: where the image came from, or
// in the build's folder, once it is off the stick.
func (b *zfsBuild) file(ctx context.Context, f File) (string, error) {
	if b.from != "" {
		at := path.Join(b.from, f.Name)
		if _, err := b.sys.Files.Stat(ctx, at); !errors.Is(err, system.ErrNotFound) {
			return at, err
		}
	}
	at := path.Join(b.dir, f.Name)
	return at, b.stick.take(ctx, f, at)
}

// copy mounts a copy of the image's Debian system that can be changed, and
// returns where. What changes is in the folder changes beside it.
func (b *zfsBuild) copy(ctx context.Context, name string, lower []string) (root, changes string, err error) {
	dir := path.Join(b.dir, name)
	root, changes = path.Join(dir, "root"), path.Join(dir, "changes")
	work := path.Join(dir, "work")
	for _, p := range []string{root, changes, work} {
		if err := mkdirAll(ctx, b.sys.Files, p); err != nil {
			return "", "", err
		}
	}
	// Nothing of it has to outlive a crash, so nothing waits for the disks.
	return root, changes, b.sys.Mounts.Mount(ctx, system.Mount{Source: "overlay", Target: root, FSType: "overlay", Options: []string{
		"lowerdir=" + strings.Join(lower, ":"), "upperdir=" + changes, "workdir=" + work, "volatile",
	}})
}

// in runs a program in a copy, as a unit of its own that makes way for
// everything else on the server. Binds are folders from elsewhere that it
// shows in the copy.
func (b *zfsBuild) in(ctx context.Context, root string, binds []string, prog string, args ...string) error {
	argv := []string{
		"--wait", "--pipe", "--collect", "--quiet", "--service-type=exec", "--unit=" + zfsUnit, "--description=Build ZFS for the image " + b.image.Version,
		"--property=RootDirectory=" + root, "--property=MountAPIVFS=yes", "--property=PrivateTmp=yes",
		// How the server finds names is Racksail's part of the system.
		"--property=BindReadOnlyPaths=/etc/resolv.conf",
		"--nice=10", "--property=CPUWeight=20", "--property=IOWeight=20", "--property=OOMScoreAdjust=1000",
		fmt.Sprintf("--property=CPUAffinity=0-%d", b.jobs-1), "--property=RuntimeMaxSec=6h",
		"--setenv=DEBIAN_FRONTEND=noninteractive", "--setenv=LC_ALL=C.UTF-8", "--setenv=HOME=/root", "--setenv=PATH=/usr/sbin:/usr/bin",
	}
	for _, bind := range binds {
		argv = append(argv, "--property=BindPaths="+bind)
	}
	_, err := run(ctx, b.sys, progSystemdRun, append(append(argv, "--", prog), args...)...)
	return err
}

// install installs packages in a copy.
func (b *zfsBuild) install(ctx context.Context, root string, binds []string, packages ...string) error {
	args := []string{"install", "-y", "-q", "--no-install-recommends", "-o", "Dpkg::Options::=--force-unsafe-io", "--"}
	return b.in(ctx, root, binds, progAptGet, append(args, packages...)...)
}

// modulesDir has the modules a server compiled for a kernel.
func modulesDir(kernel string) string { return "/usr/lib/modules/" + kernel + "/updates" }

// compile installs the compiler, the kernel's headers and ZFS's source code
// in a copy of the system, which compiles the module, and returns where the
// copy is.
func (b *zfsBuild) compile(ctx context.Context, lower []string) (string, error) {
	root, _, err := b.copy(ctx, "compile", lower)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(b.image.Boot, func(f File) bool { return f.Name == HeadersFile })
	headers, err := b.file(ctx, b.image.Boot[i])
	if err != nil {
		return "", err
	}
	// Where apt looks first, so that it only downloads the rest.
	const debs = "/var/cache/apt/archives"
	if err := mkdirAll(ctx, b.sys.Files, root+debs); err != nil {
		return "", err
	}
	if _, err := run(ctx, b.sys, progTar, "--extract", "--no-same-owner", "--file="+headers, "--directory="+root+debs); err != nil {
		return "", err
	}
	list, err := b.sys.Files.ReadDir(ctx, root+debs)
	if err != nil {
		return "", err
	}
	packages := []string{system.ZFSModulePackage}
	for _, f := range list {
		if strings.HasSuffix(f.Path, ".deb") {
			packages = append(packages, path.Join(debs, path.Base(f.Path)))
		}
	}
	if err := b.copyKey(ctx, "", root); err != nil {
		return "", err
	}
	b.log("compiling ZFS for the kernel " + b.image.Kernel + ", which takes a few minutes")
	if err := b.in(ctx, root, nil, progAptGet, "update", "-q"); err != nil {
		return "", err
	}
	err = b.install(ctx, root, nil, packages...)
	if err == nil {
		// The package compiles for the kernel that runs or the newest there
		// is, and leaves it at a word when that doesn't work.
		err = b.in(ctx, root, nil, progDkms, "autoinstall", "-k", b.image.Kernel)
	}
	if err == nil {
		_, err = b.sys.Files.Stat(ctx, root+modulesDir(b.image.Kernel))
	}
	if err != nil {
		if b.keepLog(ctx, root) {
			err = fmt.Errorf("%w; %s has what the compiler said", err, ZFSLog)
		}
		return "", err
	}
	return root, b.copyKey(ctx, root, "")
}

// keepLog keeps what the compiler said last, as the copy goes.
func (b *zfsBuild) keepLog(ctx context.Context, root string) bool {
	versions, err := b.sys.Files.ReadDir(ctx, root+dkmsDir+"/zfs")
	if err != nil {
		return false
	}
	for _, v := range versions {
		in, err := b.sys.Files.Open(ctx, path.Join(v.Path, "build/make.log"))
		if err != nil {
			continue
		}
		err = b.sys.Files.WriteFrom(ctx, ZFSLog, in, 0o644, system.Owner{})
		in.Close()
		return err == nil
	}
	return false
}

// dkmsDir has the key the server signs the modules it compiles with, which
// is made with the first of them.
const dkmsDir = "/var/lib/dkms"

// copyKey copies that key from one system to another, if there is one. The
// running system is below the empty path.
func (b *zfsBuild) copyKey(ctx context.Context, from, to string) error {
	for _, f := range []struct {
		name string
		mode fs.FileMode
	}{{"mok.key", 0o600}, {"mok.pub", 0o644}} {
		name := path.Join(dkmsDir, f.name)
		data, err := b.sys.Files.ReadFile(ctx, from+name, 64<<10)
		if errors.Is(err, system.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := mkdirAll(ctx, b.sys.Files, to+dkmsDir); err != nil {
			return err
		}
		if err := b.sys.Files.WriteFile(ctx, to+name, data, f.mode, system.Owner{}); err != nil {
			return err
		}
	}
	return nil
}

// notInLayer are what installing ZFS's programs changes beside them that no
// server should get with the layer: logs and caches, the number ZFS knows a
// server by, and the units that would mount every pool there is, which is
// up to the panel.
var notInLayer = []string{
	"/etc/hostid", "/etc/systemd/system", "/usr/share/locale", "/usr/share/man", "/var/cache", "/var/log",
}

// assemble puts the module and ZFS's programs in another copy of the
// system, and returns the folder with what that changed.
func (b *zfsBuild) assemble(ctx context.Context, lower []string, compiled string) (string, error) {
	root, changes, err := b.copy(ctx, "layer", lower)
	if err != nil {
		return "", err
	}
	// What was downloaded for the other copy does for this one.
	var binds []string
	for _, dir := range []string{"/var/lib/apt/lists", "/var/cache/apt"} {
		binds = append(binds, compiled+dir+":"+dir)
	}
	if err := b.install(ctx, root, binds, zfsPrograms); err != nil {
		return "", err
	}
	kernel := b.image.Kernel
	if _, err := run(ctx, b.sys, progCp, "-a", "--", compiled+modulesDir(kernel), root+path.Dir(modulesDir(kernel))+"/"); err != nil {
		return "", err
	}
	if _, err := run(ctx, b.sys, progDepmod, "--basedir="+root, "--", kernel); err != nil {
		return "", err
	}
	version, err := run(ctx, b.sys, progDpkgQuery, "--admindir="+compiled+"/var/lib/dpkg", "--show", "--showformat=${Version}\n", "--", system.ZFSModulePackage)
	if err != nil {
		return "", err
	}
	names, err := run(ctx, b.sys, progDpkgQuery, "--admindir="+root+"/var/lib/dpkg", "--show", "--showformat=${Package}\n")
	if err != nil {
		return "", err
	}
	packages := strings.Fields(names)
	slices.Sort(packages)
	for name, data := range map[string]string{
		system.StickZFSFile:      version,
		system.StickPackagesFile: strings.Join(slices.Compact(packages), "\n") + "\n",
	} {
		if err := mkdirAll(ctx, b.sys.Files, root+path.Dir(name)); err != nil {
			return "", err
		}
		if err := b.sys.Files.WriteFile(ctx, root+name, []byte(data), 0o644, system.Owner{}); err != nil {
			return "", err
		}
	}
	if b.st.Phase != PhaseReady {
		// Nothing else of this server outlives a restart yet, and the next
		// module has to be signed with the key that was enrolled for this
		// one. The key moves to the data pool with everything else.
		if err := b.copyKey(ctx, compiled, root); err != nil {
			return "", err
		}
	}
	if err := b.sys.Mounts.Unmount(ctx, root); err != nil {
		return "", err
	}
	for _, name := range notInLayer {
		if err := removeAll(ctx, b.sys.Files, changes+name); err != nil {
			return "", err
		}
	}
	return changes, nil
}

// load gives the running system the module, since nothing can be added to
// the layers it runs from. ZFS's programs are installed as any others.
func (b *zfsBuild) load(ctx context.Context, l Layer) error {
	at := path.Join(b.dir, "loaded")
	if err := b.mountLayer(ctx, path.Join(b.dir, l.Name()), at); err != nil {
		return err
	}
	modules := modulesDir(b.image.Kernel)
	if _, err := run(ctx, b.sys, progCp, "-a", "--", at+modules, path.Dir(modules)+"/"); err != nil {
		return err
	}
	if _, err := run(ctx, b.sys, progDepmod, "--", b.image.Kernel); err != nil {
		return err
	}
	version, err := b.sys.Files.ReadFile(ctx, at+system.StickZFSFile, 256)
	if err != nil {
		return err
	}
	if err := b.sys.Files.WriteFile(ctx, system.StickZFSFile, version, 0o644, system.Owner{}); err != nil {
		return err
	}
	// Where Secure Boot is on, the firmware has to trust the server's key
	// first, which the panel sees to.
	if _, err := run(ctx, b.sys, progModprobe, "zfs"); err != nil {
		b.log("the kernel doesn't take the ZFS module yet: " + err.Error())
	}
	return nil
}
