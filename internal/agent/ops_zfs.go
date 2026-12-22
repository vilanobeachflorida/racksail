package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/debian"
)

// Setting ZFS up on a server that was installed to a disk takes four
// steps, which the storage module plans before the first ZFS pool: contrib
// turned on for ZFS alone, the headers of the kernels DKMS compiles ZFS's
// module for, the packages, whose installation compiles it, and the module
// loaded. A server that runs from a USB stick builds ZFS into its image
// instead (ops_usb.go), and these steps leave it as it is.

// zfsSourceEffect is what turning contrib on for ZFS does.
func zfsSourceEffect(source string) system.Effect {
	return system.Effect{Type: system.EffectPackage, Action: "add-source", Target: "Debian contrib", Detail: "for ZFS alone", Source: source}
}

// EnsureZFSSource turns Debian's contrib component on for ZFS alone.
var EnsureZFSSource = Register(Def[Empty, Result]{
	Name:    "EnsureZFSSource",
	Summary: "Turn on Debian's contrib for ZFS",
	Description: "Debian keeps ZFS in contrib, which a server doesn't have. This adds contrib from the Debian mirrors of the server's own sources, " +
		"pinned so that apt installs from it what Debian builds from ZFS's source package and nothing else, and downloads the package lists. " +
		"A server whose own sources have contrib already gets nothing of the kind, and one that runs from a USB stick is left as it is.",
	Effects: func(Empty) []system.Effect { return []system.Effect{zfsSourceEffect("")} },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return Result{}, err
		}
		if facts.Stick != nil {
			return Unchanged(), nil
		}
		codename := facts.OS.VersionCodename
		if codename == "" {
			codename = debian.Release
		}
		files := env.System.Files
		entries, err := system.ReadAptSources(ctx, files, system.ZFSSourcesFile)
		if err != nil {
			return Result{}, err
		}
		ours := []string{system.ZFSPrefsFile, system.ZFSSourcesFile}
		if system.ContribOn(entries, codename) {
			// Someone turned contrib on for everything, whose pin would only
			// keep the rest of it out.
			return dropZFSSource(ctx, env, ours)
		}
		sources, prefs, err := system.ZFSSources(system.DebianEntries(entries, codename))
		if err != nil {
			return Result{}, ErrConflict.Wrap(err, "op", "EnsureZFSSource", "reason", err.Error())
		}
		var uris []string
		for _, e := range system.DebianEntries(entries, codename) {
			uris = append(uris, e.URIs...)
		}
		effect := zfsSourceEffect(strings.Join(slices.Compact(uris), " "))
		want := map[string][]byte{system.ZFSPrefsFile: prefs, system.ZFSSourcesFile: sources}
		same := true
		for _, name := range ours {
			have, err := files.ReadFile(ctx, name, 1<<20)
			if err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
			same = same && err == nil && bytes.Equal(have, want[name])
		}
		if same {
			return Unchanged(), nil
		}
		if env.Check {
			return Changed(effect), nil
		}
		// The pin goes first, so apt never sees contrib without it.
		for _, name := range ours {
			if err := files.WriteFile(ctx, name, want[name], 0o644, system.Owner{}); err != nil {
				return Result{}, err
			}
		}
		return Changed(effect), env.System.Packages.UpdateIndex(ctx)
	},
})

// dropZFSSource removes the files that turned contrib on for ZFS alone.
func dropZFSSource(ctx context.Context, env *Env, ours []string) (Result, error) {
	var effects []system.Effect
	for _, name := range ours {
		if _, err := env.System.Files.Stat(ctx, name); errors.Is(err, system.ErrNotFound) {
			continue
		} else if err != nil {
			return Result{}, err
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: name, Detail: "the server's own sources have contrib"})
	}
	if len(effects) == 0 || env.Check {
		return Result{Changed: len(effects) > 0, Effects: effects}, nil
	}
	// The source goes first, so apt never sees it without its pin.
	for _, name := range slices.Backward(ours) {
		if err := env.System.Files.Remove(ctx, name); err != nil && !errors.Is(err, system.ErrNotFound) {
			return Result{}, err
		}
	}
	return Changed(effects...), env.System.Packages.UpdateIndex(ctx)
}

// InstallKernelHeaders installs what DKMS compiles ZFS's module against.
var InstallKernelHeaders = Register(Def[Empty, Result]{
	Name:    "InstallKernelHeaders",
	Summary: "Install the kernel headers",
	Description: "Installs the headers of the kernel that runs and of the one the server starts with next, which DKMS compiles kernel modules such as " +
		"ZFS's against, and the package of the headers of the kernels of their flavor, such as linux-headers-amd64, which brings those of each " +
		"kernel update along with it, so that DKMS compiles the modules for every new kernel. The headers of a kernel that Debian's archive " +
		"no longer has are left out when the server starts with a newer one next. A server that runs from a USB stick is left as it is.",
	Effects: func(Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectPackage, Action: "install", Target: "linux-headers", Detail: "for the kernel that runs"}}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return Result{}, err
		}
		if facts.Stick != nil {
			return Unchanged(), nil
		}
		st, err := env.System.ZFS.Status(ctx)
		if err != nil {
			return Result{}, err
		}
		running := cmpOr(st.Kernel, facts.Kernel)
		next := cmpOr(st.NextKernel(), running)
		flavor := debian.KernelFlavor(running)
		if flavor == "" {
			return Result{}, ErrConflict.New("op", "InstallKernelHeaders", "reason", "the kernel "+running+" isn't one of Debian's, whose headers DKMS needs to compile ZFS")
		}
		pk := env.System.Packages
		names := []string{"linux-headers-" + running}
		if next != running {
			names = append(names, "linux-headers-"+next)
		}
		image, err := pk.Installed(ctx, "linux-image-"+flavor)
		if err != nil {
			return Result{}, err
		}
		if len(image) > 0 {
			// The kernel comes with the newest of its flavor's, so its
			// headers do too.
			names = append(names, "linux-headers-"+flavor)
		}
		have, err := pk.Installed(ctx, names...)
		if err != nil {
			return Result{}, err
		}
		var missing []string
		for _, n := range names {
			if !slices.ContainsFunc(have, func(p system.Package) bool { return p.Name == n }) {
				missing = append(missing, n)
			}
		}
		if len(missing) == 0 {
			return Unchanged(), nil
		}
		// Debian's archive keeps the headers of its newest kernel alone, so
		// an older kernel's may be gone. That only matters when no kernel
		// the server runs now or starts with next has the module or gets it.
		fresh := env.Check
		var candidates []system.Package
		var gone error
		for _, n := range missing {
			var found []system.Package
			err := withFreshLists(ctx, pk, &fresh, func() (err error) {
				found, err = pk.Candidates(ctx, n)
				return err
			})
			switch {
			case errors.Is(err, system.ErrNotFound):
				gone = err
			case err != nil:
				return Result{}, err
			default:
				candidates = append(candidates, found...)
			}
		}
		comes := func(kernel string) bool {
			n := "linux-headers-" + kernel
			return st.ModuleFor(kernel) || !slices.Contains(missing, n) ||
				slices.ContainsFunc(candidates, func(p system.Package) bool { return p.Name == n })
		}
		if !comes(running) && !comes(next) {
			reason := "Debian's archive has no headers for the kernel " + running + ", which DKMS needs to compile ZFS; install the updates, kernel included, and restart the server first"
			if gone == nil {
				return Result{}, ErrNotFound.New("op", "InstallKernelHeaders", "reason", reason)
			}
			return Result{}, ErrNotFound.Wrap(gone, "op", "InstallKernelHeaders", "reason", reason)
		}
		if len(candidates) == 0 {
			return Unchanged(), nil
		}
		effects := packageEffects(candidates)
		if env.Check {
			return Changed(effects...), nil
		}
		var reqs []system.PackageRequest
		for _, p := range candidates {
			if slices.Contains(missing, p.Name) {
				reqs = append(reqs, system.PackageRequest{Name: p.Name})
			}
		}
		// A kernel's headers have DKMS compile the modules it has for the
		// kernel, ZFS's among them once it is installed.
		return Changed(effects...), withZFSBuildLog(ctx, env, withFreshLists(ctx, pk, &fresh, func() error { return pk.Install(ctx, reqs...) }))
	},
})

// withZFSBuildLog adds to an error of apt's that says DKMS failed to compile
// ZFS's module where what the compiler said is kept.
func withZFSBuildLog(ctx context.Context, env *Env, err error) error {
	if err == nil {
		return nil
	}
	if text := strings.ToLower(err.Error()); !strings.Contains(text, "dkms") || !strings.Contains(text, "zfs") {
		return err
	}
	if kept, _ := system.KeepZFSBuildLog(ctx, env.System.Files); kept {
		return fmt.Errorf("%w; %s has what the compiler said", err, system.ZFSBuildLog)
	}
	return err
}

// cmpOr returns the first of two strings that isn't empty.
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// zfsLoadEffect is what loading the ZFS module does.
var zfsLoadEffect = system.Effect{Type: system.EffectKernel, Action: "load-module", Target: "zfs"}

// EnsureZFSModule has the ZFS module compiled for the kernel that runs and
// loaded.
var EnsureZFSModule = Register(Def[Empty, Result]{
	Name:    "EnsureZFSModule",
	Summary: "Load the ZFS module",
	Description: "Loads the ZFS kernel module, which DKMS compiled when ZFS was installed. When it isn't compiled for the kernel that runs, as after a " +
		"kernel update without the kernel's headers, it is compiled first, which takes a few minutes. Where Secure Boot is on, the module loads " +
		"once the firmware trusts the key it is signed with; until then this fails with what to do.",
	Effects: func(Empty) []system.Effect { return []system.Effect{zfsLoadEffect} },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		st, err := zfsStatus(ctx, env)
		if err != nil {
			return Result{}, err
		}
		if st.Loaded {
			return Unchanged(), nil
		}
		if !st.Installed {
			if env.Check {
				// An earlier step installs it.
				return Changed(zfsLoadEffect), nil
			}
			return Result{}, ErrNotFound.New("op", "EnsureZFSModule", "reason", "ZFS isn't installed")
		}
		var effects []system.Effect
		running, next := st.Kernel, st.NextKernel()
		if running != "" && !st.ModuleFor(running) {
			if next != running && st.ModuleFor(next) {
				return Result{}, ErrConflict.New("op", "EnsureZFSModule", "reason",
					"ZFS is compiled for the kernel "+next+", which the server starts with next; restart the server to load it")
			}
			effects = append(effects, system.Effect{Type: system.EffectKernel, Action: "compile-module", Target: "zfs", Detail: running})
			if !env.Check {
				env.say("compiling ZFS for the kernel " + running + ", which takes a few minutes")
				if err := env.System.ZFS.Build(ctx, running); err != nil {
					return Result{}, err
				}
			}
		}
		if st.SecureBoot && !st.KeyEnrolled {
			return Result{}, ErrConflict.New("op", "EnsureZFSModule", "reason", zfsKeyReason(st))
		}
		effects = append(effects, zfsLoadEffect)
		if env.Check {
			return Changed(effects...), nil
		}
		return Changed(effects...), env.System.ZFS.Load(ctx)
	},
})

// zfsStatus says where ZFS stands. A server that runs from a USB stick has
// ZFS compiled into its image for the kernel the image has, so what is
// compiled for each kernel is left out on one.
func zfsStatus(ctx context.Context, env *Env) (system.ZFSStatus, error) {
	st, err := env.System.ZFS.Status(ctx)
	if err != nil {
		return st, err
	}
	facts, err := env.System.Facts.Facts(ctx)
	if err != nil {
		return st, err
	}
	if facts.Stick != nil {
		st.Kernel, st.Kernels = "", nil
	}
	return st, nil
}

// zfsKeyReason says what Secure Boot waits for before it loads the ZFS
// module.
func zfsKeyReason(st system.ZFSStatus) string {
	if st.KeyPending {
		return "the ZFS module's signing key waits to be enrolled at the next start; restart the server and confirm it"
	}
	return "the ZFS module isn't loaded, because Secure Boot only loads it once its signing key is enrolled; enroll it and restart the server"
}
