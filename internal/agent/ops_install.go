package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The installer's operations set up a new system below system.InstallTarget
// from the installer image. They are local: only the installer, in the
// agent's own process, runs them, and none of them takes a path outside the
// target.

// Programs the installer's operations run, on the installer image and inside
// the system being installed.
const (
	progMmdebstrap    = "/usr/bin/mmdebstrap"
	progChroot        = "/usr/sbin/chroot"
	progLocaleGen     = "/usr/sbin/locale-gen"
	progSysusers      = "/usr/bin/systemd-sysusers"
	progTmpfiles      = "/usr/bin/systemd-tmpfiles"
	progUseradd       = "/usr/sbin/useradd"
	progChown         = "/usr/bin/chown"
	progSystemctl     = "/usr/bin/systemctl"
	progGrubInstall   = "/usr/sbin/grub-install"
	progUpdateGrub    = "/usr/sbin/update-grub"
	progUpdateInitrfs = "/usr/sbin/update-initramfs"
)

// bootstrapTimeout bounds installing Debian from one mirror, which downloads
// a few hundred megabytes.
const bootstrapTimeout = 90 * time.Minute

// mirrorDialTimeout bounds asking a plain HTTP mirror whether it answers.
const mirrorDialTimeout = 5 * time.Second

// InstallTargetInput describes the system's Btrfs filesystem and how to
// mount it below the target.
type InstallTargetInput struct {
	// Devices are the filesystem's devices; the first is mounted.
	Devices []string `json:"devices" doc:"The devices of the system's Btrfs filesystem"`
	// ESP is mounted at /boot/efi; empty on a machine that boots with BIOS
	// only.
	ESP        string                   `json:"esp,omitempty" doc:"The EFI system partition mounted at /boot/efi"`
	Subvolumes []system.SystemSubvolume `json:"subvolumes" doc:"The subvolumes, the root's first"`
	// KeepData keeps the data subvolumes of a filesystem a reinstall finds,
	// and makes the others afresh.
	KeepData bool `json:"keepData,omitempty" doc:"Keep the data subvolumes of the filesystem that is there"`
}

// Validate implements Input.
func (in InstallTargetInput) Validate() error {
	if len(in.Devices) == 0 || len(in.Devices) > 16 {
		return errors.New("give between 1 and 16 devices")
	}
	for _, d := range in.Devices {
		if err := checkDevicePath(d); err != nil {
			return err
		}
	}
	if in.ESP != "" {
		if err := checkDevicePath(in.ESP); err != nil {
			return err
		}
	}
	return checkSubvolumes(in.Subvolumes)
}

func checkSubvolumes(svs []system.SystemSubvolume) error {
	if len(svs) == 0 || svs[0].Mount != "/" || svs[0].Data {
		return errors.New("the first subvolume is the root, mounted at /, and a reinstall never keeps it")
	}
	seen := map[string]bool{}
	for _, sv := range svs {
		if !subvolumeName.MatchString(sv.Name) || seen[sv.Name] {
			return fmt.Errorf("subvolume name %q", sv.Name)
		}
		seen[sv.Name] = true
		if err := cleanAbs(sv.Mount); err != nil {
			return err
		}
	}
	return nil
}

var subvolumeName = lazyregexp.New(`^@[a-z0-9_-]{0,31}$`)

// target returns the path of p, a path of the installed system, below the
// target.
func target(p string) string { return path.Join(system.InstallTarget, p) }

// targetMounts lists what is mounted at or below the target, deepest first,
// so they can be unmounted in that order.
func targetMounts(ctx context.Context, sys *system.Backend) ([]system.Mount, error) {
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []system.Mount
	for _, m := range mounts {
		if under(m.Target, []string{system.InstallTarget}) {
			out = append(out, m)
		}
	}
	slices.SortStableFunc(out, func(a, b system.Mount) int { return strings.Count(b.Target, "/") - strings.Count(a.Target, "/") })
	return out, nil
}

// releaseTarget unmounts everything below the target.
func releaseTarget(ctx context.Context, sys *system.Backend) (bool, error) {
	mounts, err := targetMounts(ctx, sys)
	if err != nil {
		return false, err
	}
	for _, m := range mounts {
		if err := sys.Mounts.Unmount(ctx, m.Target); err != nil && !errors.Is(err, system.ErrNotFound) {
			return false, fmt.Errorf("unmounting %s: %w", m.Target, err)
		}
	}
	return len(mounts) > 0, nil
}

// mkdirAll makes p and what is missing above it, with mode 0755.
func mkdirAll(ctx context.Context, f system.Files, p string) error {
	if _, err := f.Stat(ctx, p); err == nil {
		return nil
	}
	if parent := path.Dir(p); parent != p {
		if err := mkdirAll(ctx, f, parent); err != nil {
			return err
		}
	}
	if err := f.Mkdir(ctx, p, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// checkFilesystem makes sure a device holds the filesystem the installer
// expects, so a mistaken device is refused before anything is mounted.
func checkFilesystem(ctx context.Context, sys *system.Backend, dev, fstype string) error {
	disks, err := sys.Disks.List(ctx)
	if err != nil {
		return err
	}
	found, ok := system.FindDevice(disks, dev)
	if !ok {
		return fmt.Errorf("device %s: %w", dev, system.ErrNotFound)
	}
	if found.Disk.System {
		return fmt.Errorf("%s holds the running system: %w", dev, system.ErrExists)
	}
	if found.FSType() != fstype {
		return fmt.Errorf("%s holds %q, not %s: %w", dev, found.FSType(), fstype, system.ErrInvalid)
	}
	return nil
}

func installTargetEffects(in InstallTargetInput) []system.Effect {
	out := []system.Effect{}
	for _, sv := range in.Subvolumes {
		if in.KeepData && sv.Data {
			out = append(out, system.Effect{Type: system.EffectStorage, Action: "keep", Target: sv.Name, Detail: sv.Mount})
			continue
		}
		out = append(out, system.Effect{Type: system.EffectStorage, Action: "create", Target: sv.Name, Detail: sv.Mount})
	}
	out = append(out, system.Effect{Type: system.EffectStorage, Action: "mount", Target: system.InstallTarget, Detail: strings.Join(in.Devices, ",")})
	return out
}

// PrepareInstallTarget creates the system's subvolumes and mounts them below
// the target.
var PrepareInstallTarget = Register(Def[InstallTargetInput, Result]{
	Name:    "PrepareInstallTarget",
	Summary: "Lay out and mount the system being installed",
	Description: "Creates the subvolumes of the system's Btrfs filesystem, turns copy-on-write off where databases live, and mounts " +
		"them and the EFI system partition below /target. A reinstall that keeps data keeps the data subvolumes and makes " +
		"the root afresh. Whatever was mounted below /target before is unmounted first, so the step can be run again.",
	Local:   true,
	Effects: installTargetEffects,
	Run: func(ctx context.Context, env *Env, in InstallTargetInput) (Result, error) {
		sys := env.System
		for _, d := range in.Devices {
			if err := checkFilesystem(ctx, sys, d, "btrfs"); err != nil {
				return Result{}, err
			}
		}
		if in.ESP != "" {
			if err := checkFilesystem(ctx, sys, in.ESP, "vfat"); err != nil {
				return Result{}, err
			}
		}
		effects := installTargetEffects(in)
		if env.Check {
			return Changed(effects...), nil
		}
		if _, err := releaseTarget(ctx, sys); err != nil {
			return Result{}, err
		}
		if err := mkdirAll(ctx, sys.Files, system.InstallTarget); err != nil {
			return Result{}, err
		}
		// The top of the filesystem, where the subvolumes are.
		top := system.Mount{Source: in.Devices[0], Target: system.InstallTarget, FSType: "btrfs", Options: []string{"subvolid=5"}}
		if err := sys.Mounts.Mount(ctx, top); err != nil {
			return Result{}, fmt.Errorf("mounting the top of %s: %w", in.Devices[0], err)
		}
		layout := func() error {
			for _, sv := range in.Subvolumes {
				p := path.Join(system.InstallTarget, sv.Name)
				_, statErr := sys.Files.Stat(ctx, p)
				exists := statErr == nil
				if exists && !(in.KeepData && sv.Data) {
					// What a reinstall doesn't keep starts empty.
					if err := deleteSubvolumeTree(ctx, sys, p); err != nil {
						return fmt.Errorf("removing the old %s: %w", sv.Name, err)
					}
					exists = false
				}
				if !exists {
					if err := sys.Btrfs.CreateSubvolume(ctx, p); err != nil {
						return fmt.Errorf("creating %s: %w", sv.Name, err)
					}
				}
				if sv.NoCOW {
					if err := sys.Btrfs.SetNoCOW(ctx, p); err != nil {
						return fmt.Errorf("turning copy-on-write off on %s: %w", sv.Name, err)
					}
				}
			}
			return nil
		}
		err := layout()
		if uerr := sys.Mounts.Unmount(ctx, system.InstallTarget); err == nil && uerr != nil {
			err = fmt.Errorf("unmounting the top of %s: %w", in.Devices[0], uerr)
		}
		if err != nil {
			return Result{}, err
		}
		for _, sv := range in.Subvolumes {
			mp := target(sv.Mount)
			if err := mkdirAll(ctx, sys.Files, mp); err != nil {
				return Result{}, err
			}
			m := system.Mount{Source: in.Devices[0], Target: mp, FSType: "btrfs", Options: system.SubvolumeMountOptions(sv)}
			if err := sys.Mounts.Mount(ctx, m); err != nil {
				return Result{}, fmt.Errorf("mounting %s at %s: %w", sv.Name, mp, err)
			}
		}
		if in.ESP != "" {
			mp := target("/boot/efi")
			if err := mkdirAll(ctx, sys.Files, mp); err != nil {
				return Result{}, err
			}
			if err := sys.Mounts.Mount(ctx, system.Mount{Source: in.ESP, Target: mp, FSType: "vfat", Options: []string{"umask=0077"}}); err != nil {
				return Result{}, fmt.Errorf("mounting the EFI system partition: %w", err)
			}
		}
		return Changed(effects...), nil
	},
})

// deleteSubvolumeTree deletes a subvolume of the filesystem mounted at the
// target together with the subvolumes nested in it, deepest first. An old
// root can hold some, such as /var/lib/machines or a container engine's
// storage, and Btrfs refuses to delete a subvolume that still holds others.
func deleteSubvolumeTree(ctx context.Context, sys *system.Backend, p string) error {
	all, err := sys.Btrfs.Subvolumes(ctx, system.InstallTarget)
	if err != nil {
		return err
	}
	var nested []string
	for _, sv := range all {
		if strings.HasPrefix(sv.Path, p+"/") {
			nested = append(nested, sv.Path)
		}
	}
	slices.SortStableFunc(nested, func(a, b string) int { return strings.Count(b, "/") - strings.Count(a, "/") })
	for _, sv := range append(nested, p) {
		if err := sys.Btrfs.DeleteSubvolume(ctx, sv); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseInstallTarget unmounts the system being installed.
var ReleaseInstallTarget = Register(Def[Empty, Result]{
	Name:        "ReleaseInstallTarget",
	Summary:     "Unmount the system being installed",
	Description: "Unmounts everything below /target, deepest first, so the new system's filesystems are clean when the machine restarts.",
	Local:       true,
	Effects: func(Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "unmount", Target: system.InstallTarget}}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		mounts, err := targetMounts(ctx, env.System)
		if err != nil {
			return Result{}, err
		}
		if len(mounts) == 0 {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "unmount", Target: system.InstallTarget}
		if env.Check {
			return Changed(effect), nil
		}
		if _, err := releaseTarget(ctx, env.System); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// BootstrapInput says which Debian to install below the target, from where.
type BootstrapInput struct {
	Suite string `json:"suite" doc:"The Debian release, such as trixie"`
	Arch  string `json:"arch" doc:"amd64 or arm64"`
	// Mirrors are tried in order: the first that answers is used, and when
	// installing from it fails, the next one that answers.
	Mirrors        []string `json:"mirrors" doc:"Debian mirrors, tried in order until Debian is installed from one"`
	SecurityMirror string   `json:"securityMirror" doc:"Where Debian's security updates come from"`
	Packages       []string `json:"packages" doc:"Packages to install besides Debian's important ones"`
	// Components are archive areas besides main, such as the non-free
	// firmware the installer's firmware image adds.
	Components []string `json:"components,omitempty" doc:"Archive areas besides main: contrib, non-free or non-free-firmware"`
}

var (
	suitePattern       = lazyregexp.New(`^[a-z]{3,16}$`)
	debianPackageName  = lazyregexp.New(`^[a-z0-9][a-z0-9+.-]{1,63}$`)
	errNoMirrorAnswers = errors.New("none of the Debian mirrors answered")
)

func checkMirror(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("mirror %q must be an http or https URL", raw)
	}
	return nil
}

// Validate implements Input.
func (in BootstrapInput) Validate() error {
	if !suitePattern.MatchString(in.Suite) {
		return fmt.Errorf("suite %q", in.Suite)
	}
	if in.Arch != "amd64" && in.Arch != "arm64" {
		return fmt.Errorf("architecture %q", in.Arch)
	}
	if len(in.Mirrors) == 0 || len(in.Mirrors) > 8 {
		return errors.New("give between 1 and 8 mirrors")
	}
	for _, m := range append(slices.Clone(in.Mirrors), in.SecurityMirror) {
		if err := checkMirror(m); err != nil {
			return err
		}
	}
	if len(in.Packages) > 256 {
		return errors.New("too many packages")
	}
	for _, c := range in.Components {
		if c != "contrib" && c != "non-free" && c != "non-free-firmware" {
			return fmt.Errorf("archive area %q isn't contrib, non-free or non-free-firmware", c)
		}
	}
	for _, p := range in.Packages {
		if !debianPackageName.MatchString(p) {
			return fmt.Errorf("package %q", p)
		}
	}
	return nil
}

// BootstrapResult says which mirror Debian came from.
type BootstrapResult struct {
	Result
	Mirror string `json:"mirror,omitempty" doc:"The mirror Debian was installed from"`
}

// MmdebstrapArgs are the arguments mmdebstrap installs Debian below the
// target with. The target already holds the mounted subvolumes, so the
// check for an empty directory is skipped.
func MmdebstrapArgs(in BootstrapInput, mirror string) []string {
	components := append([]string{"main"}, in.Components...)
	args := []string{
		"--mode=root", "--variant=important", "--skip=check/empty",
		"--architectures=" + in.Arch, "--components=" + strings.Join(components, ","),
		"--aptopt=Acquire::Retries \"3\"",
	}
	if len(in.Packages) > 0 {
		args = append(args, "--include="+strings.Join(in.Packages, ","))
	}
	mirror = strings.TrimSuffix(mirror, "/")
	security := strings.TrimSuffix(in.SecurityMirror, "/")
	areas := strings.Join(components, " ")
	return append(args, "--", in.Suite, system.InstallTarget,
		"deb "+mirror+" "+in.Suite+" "+areas,
		"deb "+mirror+" "+in.Suite+"-updates "+areas,
		"deb "+security+" "+in.Suite+"-security "+areas)
}

// mirrorAnswers asks a mirror whether it answers. One reached over HTTPS is
// asked for the suite's release file. Downloads only go over HTTPS, so a
// plain HTTP mirror, such as one on the local network that the answers name,
// is asked for a connection to its port instead, and one that takes it but
// then fails mmdebstrap gives way to the next mirror all the same.
func mirrorAnswers(ctx context.Context, sys *system.Backend, suite, mirror string) error {
	u, err := url.Parse(mirror)
	if err != nil {
		return err
	}
	if u.Scheme == "http" {
		port := u.Port()
		if port == "" {
			port = "80"
		}
		res, err := sys.Probe.Dial(ctx, system.DialRequest{Address: net.JoinHostPort(u.Hostname(), port), Timeout: mirrorDialTimeout})
		if err != nil {
			return err
		}
		if !res.Connected {
			return fmt.Errorf("no connection to port %s: %s", port, res.Error)
		}
		return nil
	}
	r, err := sys.Packages.Fetch(ctx, strings.TrimSuffix(mirror, "/")+"/dists/"+suite+"/InRelease")
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = io.CopyN(io.Discard, r, 1)
	return err
}

// reachableMirror returns the first of mirrors that answers and the ones
// after it, or why each didn't answer.
func reachableMirror(ctx context.Context, sys *system.Backend, suite string, mirrors []string) (string, []string, error) {
	var errs []error
	for i, m := range mirrors {
		err := mirrorAnswers(ctx, sys, suite, m)
		if err == nil {
			return m, mirrors[i+1:], nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", m, err))
	}
	return "", nil, errors.Join(errs...)
}

// clearRoot removes what a failed mmdebstrap left on the new system's root,
// so the next mirror starts from the root as empty as the first one had it.
// The filesystems mounted below the root stay, with what they hold: the data
// subvolumes a reinstall keeps, and the EFI system partition.
func clearRoot(ctx context.Context, sys *system.Backend) error {
	mounts, err := targetMounts(ctx, sys)
	if err != nil {
		return err
	}
	var kept []string
	for _, m := range mounts {
		if m.Target != system.InstallTarget {
			kept = append(kept, m.Target)
		}
	}
	return clearAround(ctx, sys.Files, system.InstallTarget, kept)
}

// clearAround removes what dir holds but the mount points kept. Removing a
// directory removes what is mounted inside it too, so one that leads to a
// mount point is cleared around it instead.
func clearAround(ctx context.Context, f system.Files, dir string, kept []string) error {
	entries, err := f.ReadDir(ctx, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := e.Path
		switch {
		case slices.Contains(kept, p):
		case slices.ContainsFunc(kept, func(k string) bool { return strings.HasPrefix(k, p+"/") }):
			if err := clearAround(ctx, f, p, kept); err != nil {
				return err
			}
		default:
			if err := f.RemoveAll(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// BootstrapDebian installs Debian below the target with mmdebstrap.
var BootstrapDebian = Register(Def[BootstrapInput, BootstrapResult]{
	Name:    "BootstrapDebian",
	Summary: "Install Debian onto the new system",
	Description: "Installs Debian's important packages and the ones given below /target with mmdebstrap, which checks everything " +
		"it downloads against Debian's archive keys, from the first of the mirrors that answers. When mmdebstrap fails partway, " +
		"as it does when a mirror goes away or serves a broken file, the next mirror that answers takes over on a root cleared of " +
		"what it left. The new system's apt sources name the mirror Debian came from and Debian's security archive.",
	Local: true,
	Effects: func(in BootstrapInput) []system.Effect {
		return []system.Effect{{Type: system.EffectDownload, Action: "install", Target: "debian " + in.Suite, Detail: in.Mirrors[0]}}
	},
	Run: func(ctx context.Context, env *Env, in BootstrapInput) (BootstrapResult, error) {
		mirror, rest, err := reachableMirror(ctx, env.System, in.Suite, in.Mirrors)
		if err != nil {
			return BootstrapResult{}, fmt.Errorf("%w: %w", errNoMirrorAnswers, err)
		}
		effect := func(mirror string) system.Effect {
			return system.Effect{Type: system.EffectDownload, Action: "install", Target: "debian " + in.Suite, Detail: mirror}
		}
		if env.Check {
			return BootstrapResult{Result: Changed(effect(mirror)), Mirror: mirror}, nil
		}
		if _, err := env.System.Files.Stat(ctx, system.InstallTarget); err != nil {
			return BootstrapResult{}, fmt.Errorf("the new system isn't mounted at %s: %w", system.InstallTarget, err)
		}
		var failed []error
		for {
			cmd := system.Command{Path: progMmdebstrap, Args: MmdebstrapArgs(in, mirror), Timeout: bootstrapTimeout, Env: []string{"LC_ALL=C.UTF-8"}}
			_, runErr := env.System.Exec.Run(ctx, cmd)
			if runErr == nil {
				return BootstrapResult{Result: Changed(effect(mirror)), Mirror: mirror}, nil
			}
			failed = append(failed, fmt.Errorf("installing Debian from %s: %w", mirror, runErr))
			if ctx.Err() != nil || len(rest) == 0 {
				return BootstrapResult{}, errors.Join(failed...)
			}
			next, after, err := reachableMirror(ctx, env.System, in.Suite, rest)
			if err != nil {
				return BootstrapResult{}, errors.Join(append(failed, fmt.Errorf("no other Debian mirror answered: %w", err))...)
			}
			if err := clearRoot(ctx, env.System); err != nil {
				return BootstrapResult{}, errors.Join(append(failed, fmt.Errorf("clearing what mmdebstrap left on the new system: %w", err))...)
			}
			if env.Log != nil {
				env.Log.Warn("installing Debian from the next mirror", "failed", mirror, "next", next, "error", runErr)
			}
			mirror, rest = next, after
		}
	},
})

// TargetFile is a file of the system being installed.
type TargetFile struct {
	Path    string      `json:"path" doc:"The file's path in the installed system, such as /etc/hostname"`
	Content []byte      `json:"content" doc:"The file's contents"`
	Mode    fs.FileMode `json:"mode" doc:"The file's permissions"`
}

// TargetFilesInput lists files to write into the system being installed,
// or into an installed system mounted at the target to repair it.
type TargetFilesInput struct {
	Files []TargetFile `json:"files" doc:"The files to write"`
	// Remove lists files that go, such as the network files of a VLAN
	// that a repaired network no longer has.
	Remove []string `json:"remove,omitempty" doc:"Files of the installed system to remove, such as network files a repair replaces"`
}

// maxTargetFile bounds a file the installer writes, which are all small
// configuration files it renders itself.
const maxTargetFile = 4 << 20

// Validate implements Input.
func (in TargetFilesInput) Validate() error {
	if len(in.Files) == 0 || len(in.Files) > 128 || len(in.Remove) > 32 {
		return errors.New("give between 1 and 128 files, and at most 32 to remove")
	}
	for _, p := range in.Remove {
		if err := cleanAbs(p); err != nil || p == "/" || slices.ContainsFunc(in.Files, func(f TargetFile) bool { return f.Path == p }) {
			return fmt.Errorf("path %q to remove must be an absolute, clean path of a file that isn't also written", p)
		}
	}
	for _, f := range in.Files {
		if err := cleanAbs(f.Path); err != nil || f.Path == "/" {
			return fmt.Errorf("path %q must be an absolute, clean path of a file", f.Path)
		}
		if len(f.Content) > maxTargetFile {
			return fmt.Errorf("%s is larger than %d bytes", f.Path, maxTargetFile)
		}
		if f.Mode&^fs.ModePerm != 0 || f.Mode&0o022 != 0 {
			return fmt.Errorf("%s: mode %o; files the installer writes are only writable by root", f.Path, f.Mode)
		}
	}
	return nil
}

// WriteTargetFiles writes configuration files into the system being
// installed.
var WriteTargetFiles = Register(Def[TargetFilesInput, Result]{
	Name:    "WriteTargetFiles",
	Summary: "Write the new system's configuration",
	Description: "Writes files the installer rendered, such as the hostname, the network's configuration and Racksail's settings, " +
		"into the system mounted at /target, owned by root, creating the directories above them.",
	Local: true,
	Effects: func(in TargetFilesInput) []system.Effect {
		var out []system.Effect
		for _, f := range in.Files {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: target(f.Path), DiskBytes: int64(len(f.Content))})
		}
		for _, p := range in.Remove {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "remove", Target: target(p)})
		}
		return out
	},
	Run: func(ctx context.Context, env *Env, in TargetFilesInput) (Result, error) {
		files := env.System.Files.Beneath(system.InstallTarget)
		var effects []system.Effect
		for _, f := range in.Files {
			p := target(f.Path)
			if cur, err := files.ReadFile(ctx, p, maxTargetFile); err == nil && bytes.Equal(cur, f.Content) {
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: p, DiskBytes: int64(len(f.Content))})
			if env.Check {
				continue
			}
			if err := mkdirAll(ctx, files, path.Dir(p)); err != nil {
				return Result{}, err
			}
			if err := files.WriteFile(ctx, p, f.Content, f.Mode, system.Owner{}); err != nil {
				return Result{}, fmt.Errorf("writing %s: %w", p, err)
			}
		}
		for _, r := range in.Remove {
			p := target(r)
			if _, err := files.Stat(ctx, p); errors.Is(err, system.ErrNotFound) {
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: p})
			if env.Check {
				continue
			}
			if err := files.Remove(ctx, p); err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, fmt.Errorf("removing %s: %w", p, err)
			}
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// TargetFstabInput describes the filesystems the installed system mounts.
type TargetFstabInput struct {
	Device     string                   `json:"device" doc:"A device of the system's Btrfs filesystem"`
	ESP        string                   `json:"esp,omitempty" doc:"The EFI system partition mounted at /boot/efi"`
	Subvolumes []system.SystemSubvolume `json:"subvolumes" doc:"The subvolumes, the root's first"`
}

// Validate implements Input.
func (in TargetFstabInput) Validate() error {
	if err := checkDevicePath(in.Device); err != nil {
		return err
	}
	if in.ESP != "" {
		if err := checkDevicePath(in.ESP); err != nil {
			return err
		}
	}
	return checkSubvolumes(in.Subvolumes)
}

// deviceUUID returns the UUID of the filesystem on dev.
func deviceUUID(ctx context.Context, sys *system.Backend, dev string) (string, error) {
	disks, err := sys.Disks.List(ctx)
	if err != nil {
		return "", err
	}
	found, ok := system.FindDevice(disks, dev)
	if !ok || found.UUID() == "" {
		return "", fmt.Errorf("no filesystem UUID for %s: %w", dev, system.ErrNotFound)
	}
	return found.UUID(), nil
}

// WriteTargetFstab writes the installed system's /etc/fstab.
var WriteTargetFstab = Register(Def[TargetFstabInput, Result]{
	Name:    "WriteTargetFstab",
	Summary: "Write the new system's file systems table",
	Description: "Writes /etc/fstab of the system mounted at /target, naming its Btrfs filesystem and its EFI system partition by " +
		"their UUIDs, which only exist once they are formatted.",
	Local: true,
	Effects: func(in TargetFstabInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: target("/etc/fstab")}}
	},
	Run: func(ctx context.Context, env *Env, in TargetFstabInput) (Result, error) {
		root, err := deviceUUID(ctx, env.System, in.Device)
		if err != nil {
			return Result{}, err
		}
		tab := system.Fstab{RootUUID: root, Subvolumes: in.Subvolumes}
		if in.ESP != "" {
			if tab.ESPUUID, err = deviceUUID(ctx, env.System, in.ESP); err != nil {
				return Result{}, err
			}
		}
		content, err := tab.Render()
		if err != nil {
			return Result{}, err
		}
		return WriteTargetFiles.def.Run(ctx, env, TargetFilesInput{Files: []TargetFile{{Path: "/etc/fstab", Content: content, Mode: 0o644}}})
	},
})

// TargetAdmin is the person who administers the installed server.
type TargetAdmin struct {
	Username     string   `json:"username" doc:"Their login name"`
	PasswordHash string   `json:"passwordHash,omitempty" doc:"A yescrypt or SHA-512 crypt hash of their password, never the password"`
	SSHKeys      []string `json:"sshKeys,omitempty" doc:"Their SSH public keys"`
}

// validate checks a login that gets to administer a server.
func (a TargetAdmin) validate() error {
	if !loginName.MatchString(a.Username) || ReservedName(a.Username) {
		return fmt.Errorf("login name %q", a.Username)
	}
	if a.PasswordHash != "" && !cryptHash.MatchString(a.PasswordHash) {
		return errors.New("the admin's password must be a yescrypt or SHA-512 crypt hash")
	}
	if a.PasswordHash == "" && len(a.SSHKeys) == 0 {
		return errors.New("the admin needs a password or an SSH key to sign in with")
	}
	for _, k := range a.SSHKeys {
		if !sshKeyPattern.MatchString(k) {
			return errors.New("an SSH key isn't an OpenSSH public key")
		}
	}
	return nil
}

// SystemSetupInput finishes the installed system: Racksail's binary, its
// users and directories, the admin's login and the services that start at
// boot.
type SystemSetupInput struct {
	// Binary is where the installed system runs racksail from; the
	// installer copies its own executable there.
	Binary string      `json:"binary" doc:"Where the installed system keeps the racksail executable"`
	Source string      `json:"source" doc:"The racksail executable on the installer image that is copied"`
	Admin  TargetAdmin `json:"admin" doc:"The admin's login on the server"`
	// Handovers are files the installer leaves for the panel, such as the
	// admin's account it makes its first admin from, which must belong to
	// the panel's user.
	Handovers []string `json:"handovers,omitempty" doc:"Files the installer leaves for the panel, such as its first admin's account, which go to the panel's user"`
	// Enable lists the units started at boot.
	Enable []string `json:"enable" doc:"The units the installed system starts at boot"`
}

var (
	loginName     = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)
	cryptHash     = lazyregexp.New(`^\$(y|6)\$[./A-Za-z0-9$=]{8,200}$`)
	sshKeyPattern = lazyregexp.New(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/=]{16,}( [^\r\n]{0,256})?$`)
)

// Validate implements Input.
func (in SystemSetupInput) Validate() error {
	for _, p := range []string{in.Binary, in.Source} {
		if err := cleanAbs(p); err != nil {
			return err
		}
	}
	if len(in.Handovers) > 8 {
		return errors.New("give at most 8 handovers")
	}
	for _, h := range in.Handovers {
		if err := cleanAbs(h); err != nil || path.Dir(h) != system.StateDir {
			return fmt.Errorf("the handover %q belongs in %s", h, system.StateDir)
		}
	}
	if err := in.Admin.validate(); err != nil {
		return err
	}
	if len(in.Enable) == 0 || len(in.Enable) > 32 {
		return errors.New("give between 1 and 32 units")
	}
	for _, u := range in.Enable {
		if !system.ValidUnitName(u) {
			return fmt.Errorf("unit name %q", u)
		}
	}
	return nil
}

// inTarget runs a program of the installed system.
func inTarget(ctx context.Context, sys *system.Backend, prog string, args ...string) error {
	_, err := sys.Exec.Run(ctx, system.Command{Path: progChroot, Args: append([]string{system.InstallTarget, prog}, args...), Timeout: 10 * time.Minute})
	if err != nil {
		return fmt.Errorf("%s in the new system: %w", path.Base(prog), err)
	}
	return nil
}

// hasUser reports whether the installed system has a user.
func hasUser(ctx context.Context, sys *system.Backend, name string) (bool, error) {
	passwd, err := sys.Files.Beneath(system.InstallTarget).ReadFile(ctx, target("/etc/passwd"), maxTargetFile)
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(string(passwd), "\n") {
		if strings.HasPrefix(line, name+":") {
			return true, nil
		}
	}
	return false, nil
}

// adminSudoers is where a key-only admin's sudo rule goes.
const adminSudoers = "/etc/sudoers.d/racksail-admin"

// keyOnlySudoers is that rule.
func keyOnlySudoers(username string) []byte {
	return []byte("# Written by the Racksail installer: " + username + " signs in with SSH keys and has no password.\n" +
		username + " ALL=(ALL:ALL) NOPASSWD: ALL\n")
}

func systemSetupEffects(in SystemSetupInput) []system.Effect {
	out := []system.Effect{
		{Type: system.EffectFile, Action: "write", Target: target(in.Binary)},
		{Type: system.EffectUser, Action: "create", Target: "racksail"},
		{Type: system.EffectUser, Action: "create", Target: "racksail-edge"},
		{Type: system.EffectUser, Action: "create", Target: in.Admin.Username},
	}
	if in.Admin.PasswordHash == "" {
		out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: target(adminSudoers), Detail: "sudo without a password for " + in.Admin.Username})
	}
	for _, u := range in.Enable {
		out = append(out, system.Effect{Type: system.EffectService, Action: "enable", Target: u})
	}
	return out
}

// SetUpInstalledSystem finishes the system being installed.
var SetUpInstalledSystem = Register(Def[SystemSetupInput, Result]{
	Name:    "SetUpInstalledSystem",
	Summary: "Set up Racksail on the new system",
	Description: "Copies the installer's racksail executable into the system mounted at /target, creates Racksail's system users " +
		"and directories from the sysusers.d and tmpfiles.d files written there, creates the admin's login with their password " +
		"hash and SSH keys and a place among the sudoers (without a password when they sign in with keys alone), hands the " +
		"installer's files to the panel's user and enables the units that start at boot.",
	Local:   true,
	Effects: systemSetupEffects,
	Run: func(ctx context.Context, env *Env, in SystemSetupInput) (Result, error) {
		sys := env.System
		effects := systemSetupEffects(in)
		if env.Check {
			return Changed(effects...), nil
		}
		files := sys.Files.Beneath(system.InstallTarget)
		src, err := sys.Files.Open(ctx, in.Source)
		if err != nil {
			return Result{}, fmt.Errorf("reading %s: %w", in.Source, err)
		}
		if err := mkdirAll(ctx, files, path.Dir(target(in.Binary))); err != nil {
			src.Close()
			return Result{}, err
		}
		err = files.WriteFrom(ctx, target(in.Binary), src, 0o755, system.Owner{})
		src.Close()
		if err != nil {
			return Result{}, fmt.Errorf("copying racksail into the new system: %w", err)
		}
		if err := inTarget(ctx, sys, progSysusers); err != nil {
			return Result{}, err
		}
		// systemd-tmpfiles won't run in a chroot without /proc, so the
		// installer's own works on the new system's files.
		if _, err := sys.Exec.Run(ctx, system.Command{Path: progTmpfiles, Args: []string{"--root=" + system.InstallTarget, "--create"}, Timeout: 10 * time.Minute}); err != nil {
			return Result{}, fmt.Errorf("systemd-tmpfiles for the new system: %w", err)
		}
		a := in.Admin
		exists, err := hasUser(ctx, sys, a.Username)
		if err != nil {
			return Result{}, err
		}
		if !exists {
			args := []string{"--create-home", "--shell", "/bin/bash", "--groups", adminGroups}
			if a.PasswordHash != "" {
				args = append(args, "--password", a.PasswordHash)
			}
			if err := inTarget(ctx, sys, progUseradd, append(args, "--", a.Username)...); err != nil {
				return Result{}, err
			}
		}
		if len(a.SSHKeys) > 0 {
			dir := target("/home/" + a.Username + "/.ssh")
			if err := mkdirAll(ctx, files, dir); err != nil {
				return Result{}, err
			}
			if err := files.Chmod(ctx, dir, 0o700); err != nil {
				return Result{}, err
			}
			keys := strings.Join(a.SSHKeys, "\n") + "\n"
			if err := files.WriteFile(ctx, dir+"/authorized_keys", []byte(keys), 0o600, system.Owner{}); err != nil {
				return Result{}, err
			}
			if err := inTarget(ctx, sys, progChown, "-R", "--", a.Username+":"+a.Username, "/home/"+a.Username+"/.ssh"); err != nil {
				return Result{}, err
			}
		}
		if a.PasswordHash == "" {
			// Debian's sudoers asks the sudo group for a password, which an
			// admin who signs in with keys alone doesn't have; without this
			// rule they could sign in but never become root.
			if err := mkdirAll(ctx, files, target(path.Dir(adminSudoers))); err != nil {
				return Result{}, err
			}
			if err := files.WriteFile(ctx, target(adminSudoers), keyOnlySudoers(a.Username), 0o440, system.Owner{}); err != nil {
				return Result{}, err
			}
		}
		for _, h := range in.Handovers {
			if _, err := files.Stat(ctx, target(h)); err == nil {
				if err := inTarget(ctx, sys, progChown, "--", "racksail:racksail", h); err != nil {
					return Result{}, err
				}
			}
		}
		// The locale named in /etc/default/locale exists only once
		// generated from /etc/locale.gen; without it every shell warns.
		if err := inTarget(ctx, sys, progLocaleGen); err != nil {
			return Result{}, err
		}
		if err := inTarget(ctx, sys, progSystemctl, append([]string{"enable", "--"}, in.Enable...)...); err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

// BootloaderInput says where the installed system boots from.
type BootloaderInput struct {
	Arch string `json:"arch" doc:"amd64 or arm64"`
	// ESPs are the EFI system partitions; the first is mounted at
	// /boot/efi, and each further one, on the other disks of a mirror, gets
	// a copy so the server boots from any of them.
	ESPs []string `json:"esps,omitempty" doc:"The EFI system partitions, the one mounted at /boot/efi first"`
	// BIOSDisks get GRUB's core image in their BIOS boot partitions, so the
	// server also boots on firmware without UEFI.
	BIOSDisks []string `json:"biosDisks,omitempty" doc:"Whole disks that get GRUB for BIOS firmware"`
	// UEFI says the installer image booted with UEFI, so the firmware's boot
	// entries can be written.
	UEFI bool `json:"uefi,omitempty" doc:"Whether the machine booted with UEFI, so its boot entries can be written"`
}

// Validate implements Input.
func (in BootloaderInput) Validate() error {
	switch in.Arch {
	case "amd64":
	case "arm64":
		if len(in.BIOSDisks) > 0 {
			return errors.New("arm64 machines boot with UEFI only")
		}
	default:
		return fmt.Errorf("architecture %q", in.Arch)
	}
	if len(in.ESPs) == 0 && len(in.BIOSDisks) == 0 {
		return errors.New("give EFI system partitions, BIOS disks or both")
	}
	for _, d := range append(slices.Clone(in.ESPs), in.BIOSDisks...) {
		if err := checkDevicePath(d); err != nil {
			return err
		}
	}
	return nil
}

func bootloaderEffects(in BootloaderInput) []system.Effect {
	var out []system.Effect
	for _, e := range in.ESPs {
		out = append(out, system.Effect{Type: system.EffectStorage, Action: "bootloader", Target: e, Detail: "uefi"})
	}
	for _, d := range in.BIOSDisks {
		out = append(out, system.Effect{Type: system.EffectStorage, Action: "bootloader", Target: d, Detail: "bios"})
	}
	return out
}

// GrubTarget is GRUB's EFI platform for an architecture.
func GrubTarget(arch string) string {
	if arch == "arm64" {
		return "arm64-efi"
	}
	return "x86_64-efi"
}

// InstallBootloader installs GRUB for the installed system.
var InstallBootloader = Register(Def[BootloaderInput, Result]{
	Name:    "InstallBootloader",
	Summary: "Install the new system's bootloader",
	Description: "Installs GRUB with Debian's signed shim into every EFI system partition, so Secure Boot works and the server " +
		"boots from any disk of a mirror, and into the BIOS boot partitions of the disks given, then writes GRUB's menu and the " +
		"initial RAM disk. The firmware's boot entry is written only when the installer booted with UEFI.",
	Local:   true,
	Effects: bootloaderEffects,
	Run: func(ctx context.Context, env *Env, in BootloaderInput) (Result, error) {
		sys := env.System
		effects := bootloaderEffects(in)
		if env.Check {
			return Changed(effects...), nil
		}
		// GRUB looks at the machine through the new system's /dev, /proc
		// and /sys.
		binds := []system.Mount{
			{Source: "/dev", Target: target("/dev"), FSType: "none", Options: []string{"bind"}},
			{Source: "proc", Target: target("/proc"), FSType: "proc"},
			{Source: "sysfs", Target: target("/sys"), FSType: "sysfs"},
		}
		if in.UEFI {
			binds = append(binds, system.Mount{Source: "efivarfs", Target: target("/sys/firmware/efi/efivars"), FSType: "efivarfs"})
		}
		var mounted []string
		defer func() {
			for _, mp := range slices.Backward(mounted) {
				_ = sys.Mounts.Unmount(context.WithoutCancel(ctx), mp)
			}
		}()
		for _, b := range binds {
			if err := mkdirAll(ctx, sys.Files, b.Target); err != nil {
				return Result{}, err
			}
			if err := sys.Mounts.Mount(ctx, b); err != nil && !errors.Is(err, system.ErrExists) {
				return Result{}, fmt.Errorf("mounting %s for GRUB: %w", b.Target, err)
			}
			mounted = append(mounted, b.Target)
		}
		grubEFI := GrubTarget(in.Arch)
		for i, esp := range in.ESPs {
			dir := "/boot/efi"
			if i > 0 {
				dir = fmt.Sprintf("/boot/efi%d", i+1)
				if err := mkdirAll(ctx, sys.Files, target(dir)); err != nil {
					return Result{}, err
				}
				if err := sys.Mounts.Mount(ctx, system.Mount{Source: esp, Target: target(dir), FSType: "vfat", Options: []string{"umask=0077"}}); err != nil {
					return Result{}, fmt.Errorf("mounting %s: %w", esp, err)
				}
				mounted = append(mounted, target(dir))
			}
			args := []string{"--target=" + grubEFI, "--efi-directory=" + dir, "--bootloader-id=debian", "--uefi-secure-boot", "--recheck"}
			if !in.UEFI || i > 0 {
				args = append(args, "--no-nvram")
			}
			if err := inTarget(ctx, sys, progGrubInstall, args...); err != nil {
				return Result{}, err
			}
			// The fallback path firmware boots without a boot entry, as on a
			// disk moved to another machine.
			if err := inTarget(ctx, sys, progGrubInstall, "--target="+grubEFI, "--efi-directory="+dir, "--uefi-secure-boot", "--removable", "--no-nvram"); err != nil {
				return Result{}, err
			}
		}
		for _, d := range in.BIOSDisks {
			if err := inTarget(ctx, sys, progGrubInstall, "--target=i386-pc", "--recheck", "--", d); err != nil {
				return Result{}, err
			}
		}
		if err := inTarget(ctx, sys, progUpdateInitrfs, "-u", "-k", "all"); err != nil {
			return Result{}, err
		}
		if err := inTarget(ctx, sys, progUpdateGrub); err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

// Programs that load a keyboard layout on the installer image's consoles,
// from console-setup and kbd.
const (
	progCkbcomp  = "/usr/bin/ckbcomp"
	progLoadkeys = "/usr/bin/loadkeys"
)

// keyboardLayout is a layout as console-setup names it, with an optional
// variant after a dash, as the answers file takes it.
var keyboardLayout = lazyregexp.New(`^[a-z]{2}(-[a-z0-9]+)?$`)

// ConsoleKeymapInput is the keyboard layout for the machine's consoles.
type ConsoleKeymapInput struct {
	Layout string `json:"layout" doc:"The layout as console-setup names it, with an optional variant after a dash, such as de or de-nodeadkeys" example:"de"`
}

// Validate implements Input.
func (in ConsoleKeymapInput) Validate() error {
	if !keyboardLayout.MatchString(in.Layout) {
		return fmt.Errorf("keyboard layout %q isn't a layout such as us or de-nodeadkeys", in.Layout)
	}
	return nil
}

func consoleKeymapEffects(in ConsoleKeymapInput) []system.Effect {
	return []system.Effect{{Type: system.EffectKernel, Action: "load-keymap", Target: "console", Detail: in.Layout}}
}

// SetConsoleKeymap switches the consoles of the installer image to a
// keyboard layout, as its keyboard screen does, so what someone types there
// is what their keyboard says.
var SetConsoleKeymap = Register(Def[ConsoleKeymapInput, Result]{
	Name:    "SetConsoleKeymap",
	Summary: "Switch the consoles to a keyboard layout",
	Description: "Compiles a console keymap from a keyboard layout and variant, as console-setup names them, with ckbcomp, and loads it " +
		"with loadkeys, as the installer's keyboard screen does for the console it runs on. Nothing is written to disk: the installed " +
		"system takes its layout from /etc/default/keyboard.",
	Local:   true,
	Effects: consoleKeymapEffects,
	Run: func(ctx context.Context, env *Env, in ConsoleKeymapInput) (Result, error) {
		if env.Check {
			return Changed(consoleKeymapEffects(in)...), nil
		}
		layout, variant, _ := strings.Cut(in.Layout, "-")
		args := []string{"-layout", layout}
		if variant != "" {
			args = append(args, "-variant", variant)
		}
		keymap, err := env.System.Exec.Run(ctx, system.Command{Path: progCkbcomp, Args: args, Timeout: 30 * time.Second})
		if err != nil {
			return Result{}, fmt.Errorf("compiling the %s keymap: %w", in.Layout, err)
		}
		// loadkeys reads the keymap from its standard input when given no
		// file.
		if _, err := env.System.Exec.Run(ctx, system.Command{Path: progLoadkeys, Stdin: keymap.Stdout, Timeout: 10 * time.Second}); err != nil {
			return Result{}, fmt.Errorf("loading the %s keymap: %w", in.Layout, err)
		}
		return Changed(consoleKeymapEffects(in)...), nil
	},
})
