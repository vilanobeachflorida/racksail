package linux

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var (
	packageNamePattern    = lazyregexp.New(`^[a-z0-9][a-z0-9.+-]+$`)
	packageVersionPattern = lazyregexp.New(`^[A-Za-z0-9.+~:-]+$`)
	instLine              = lazyregexp.New(`^Inst (\S+) (?:\[(\S+)\] )?\((\S+) (.*?)\s*\[(\S+)\]\)`)
)

const aptTimeout = 30 * time.Minute

// lockWait has apt wait up to five minutes for another apt or dpkg to
// finish rather than fail at once. The apt that installs Racksail's package
// is one: the package starts the panel before apt is done, and the panel
// installs what its modules need right away.
const lockWait = "DPkg::Lock::Timeout=300"

type packages struct {
	h *host

	// held is the file whose lock Hold took, for as many as holds says. A
	// process loses its locks on a file once it closes the file, however
	// often it has it open, so nothing else here opens it meanwhile.
	mu    sync.Mutex
	held  *os.File
	holds int
}

func checkPackages(names []string) error {
	for _, n := range names {
		if !packageNamePattern.MatchString(n) {
			return fmt.Errorf("package name %q: %w", n, system.ErrInvalid)
		}
	}
	return nil
}

func (p *packages) apt(ctx context.Context, args ...string) ([]byte, error) {
	out, err := p.h.run.Run(ctx, system.Command{Path: progAptGet, Args: args, Timeout: aptTimeout})
	return out.Stdout, err
}

// listsLack matches what apt says when its package lists have no such
// package or version, or name a file the mirror no longer has.
var listsLack = lazyregexp.New(`Unable to locate package|has no installation candidate|Version '[^']*' for '[^']*' was not found|\b404\s+Not Found`)

// notInLists marks an apt failure as not found when apt says its package
// lists lack what was asked for, as lists that were never downloaded, or
// are out of date, make it say. Downloading the lists may then help.
func notInLists(err error) error {
	var exit *system.ExitError
	if errors.As(err, &exit) && listsLack.MatchString(exit.Stderr) {
		return fmt.Errorf("%w: %w", err, system.ErrNotFound)
	}
	return err
}

func (p *packages) Installed(ctx context.Context, names ...string) ([]system.Package, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if err := checkPackages(names); err != nil {
		return nil, err
	}
	args := append([]string{"--show", "--showformat=${Package}\t${Version}\t${Architecture}\t${Installed-Size}\t${db:Status-Status}\n", "--"}, names...)
	out, err := p.h.exec(ctx, progDpkgQuery, args...)
	// dpkg-query exits with status 1 when some names are unknown and still
	// lists the others.
	var exitErr *system.ExitError
	if err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode == 1) {
		return nil, fmt.Errorf("querying installed packages: %w", err)
	}
	pkgs := parseDpkgQuery(out)
	if slices.Contains(names, system.ZFSModulePackage) && !slices.ContainsFunc(pkgs, func(p system.Package) bool { return p.Name == system.ZFSModulePackage }) {
		// The image of a server that runs from a USB stick has what was
		// compiled of that one instead.
		if version, err := os.ReadFile(p.h.path(system.StickZFSFile)); err == nil {
			pkgs = append(pkgs, system.Package{Name: system.ZFSModulePackage, Version: strings.TrimSpace(string(version)), Arch: "all"})
		}
	}
	return pkgs, nil
}

func parseDpkgQuery(out []byte) []system.Package {
	var pkgs []system.Package
	eachLine(out, func(line string) {
		f := strings.Split(line, "\t")
		if len(f) != 5 || f[4] != "installed" {
			return
		}
		pkgs = append(pkgs, system.Package{Name: f[0], Version: f[1], Arch: f[2], InstalledBytes: atoi64(f[3]) * 1024})
	})
	return pkgs
}

func (p *packages) Candidates(ctx context.Context, names ...string) ([]system.Package, error) {
	if err := checkPackages(names); err != nil {
		return nil, err
	}
	sim, err := p.apt(ctx, append([]string{"install", "--simulate", "-q", "--no-install-recommends", "--"}, names...)...)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", strings.Join(names, " "), notInLists(err))
	}
	pkgs := parseInst(sim)
	if len(pkgs) == 0 {
		return nil, nil
	}
	show := []string{"show", "--no-all-versions", "--"}
	for _, pkg := range pkgs {
		show = append(show, pkg.Name)
	}
	info, err := p.h.exec(ctx, progAptCache, show...)
	if err != nil {
		return nil, fmt.Errorf("reading package sizes: %w", err)
	}
	sizes := parseAptShow(info)
	for i := range pkgs {
		if s, ok := sizes[pkgs[i].Name]; ok {
			pkgs[i].DownloadBytes, pkgs[i].InstalledBytes = s.DownloadBytes, s.InstalledBytes
		}
	}
	return pkgs, nil
}

// parseInst reads the "Inst" lines of a simulated apt-get run.
func parseInst(out []byte) []system.Package {
	var pkgs []system.Package
	eachLine(out, func(line string) {
		m := instLine.FindStringSubmatch(line)
		if m == nil {
			return
		}
		pkgs = append(pkgs, system.Package{Name: m[1], Version: m[3], Origin: strings.TrimSpace(m[4]), Arch: m[5]})
	})
	return pkgs
}

// parseAptShow reads apt-cache show stanzas for their sizes.
func parseAptShow(out []byte) map[string]system.Package {
	res := map[string]system.Package{}
	for _, stanza := range bytes.Split(out, []byte("\n\n")) {
		var pkg system.Package
		eachLine(stanza, func(line string) {
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				return
			}
			value = strings.TrimSpace(value)
			switch key {
			case "Package":
				pkg.Name = value
			case "Version":
				pkg.Version = value
			case "Size":
				pkg.DownloadBytes = atoi64(value)
			case "Installed-Size":
				pkg.InstalledBytes = atoi64(value) * 1024
			}
		})
		if pkg.Name != "" {
			res[pkg.Name] = pkg
		}
	}
	return res
}

// listsInUse matches what apt says while another apt downloads the package
// lists, as Debian's daily timer does soon after a start. apt waits for
// dpkg's lock when it's told to, never for this one.
var listsInUse = lazyregexp.New(`Could not get lock /var/lib/apt/lists/lock`)

// UpdateIndex waits for another apt that downloads the lists as long as
// lockWait has apt wait for one that installs.
func (p *packages) UpdateIndex(ctx context.Context) error {
	for until := time.Now().Add(5 * time.Minute); ; {
		_, err := p.apt(ctx, "update", "-q", "-o", lockWait)
		if err == nil {
			return nil
		}
		err = fmt.Errorf("updating the package index: %w", err)
		var exit *system.ExitError
		if !errors.As(err, &exit) || !listsInUse.MatchString(exit.Stderr) || time.Now().After(until) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(2 * time.Second):
		}
	}
}

func (p *packages) Install(ctx context.Context, pkgs ...system.PackageRequest) error {
	args := []string{"install", "-y", "-q", "--no-install-recommends", "-o", lockWait,
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", "--"}
	for _, r := range pkgs {
		if !packageNamePattern.MatchString(r.Name) {
			return fmt.Errorf("package name %q: %w", r.Name, system.ErrInvalid)
		}
		if r.Version == "" {
			args = append(args, r.Name)
			continue
		}
		if !packageVersionPattern.MatchString(r.Version) {
			return fmt.Errorf("package version %q: %w", r.Version, system.ErrInvalid)
		}
		args = append(args, r.Name+"="+r.Version)
	}
	if _, err := p.apt(ctx, args...); err != nil {
		return fmt.Errorf("installing packages: %w", notInLists(err))
	}
	return nil
}

func (p *packages) Remove(ctx context.Context, purge bool, names ...string) error {
	if err := checkPackages(names); err != nil {
		return err
	}
	verb := "remove"
	if purge {
		verb = "purge"
	}
	if _, err := p.apt(ctx, append([]string{verb, "-y", "-q", "-o", lockWait, "--"}, names...)...); err != nil {
		return fmt.Errorf("removing packages: %w", err)
	}
	return nil
}

func (p *packages) Upgradable(ctx context.Context, full bool) ([]system.Package, error) {
	// A plain upgrade keeps back what would add or remove packages; its
	// simulation lists only what it would install.
	verb := "upgrade"
	if full {
		verb = "full-upgrade"
	}
	out, err := p.apt(ctx, verb, "--simulate", "-q")
	if err != nil {
		return nil, fmt.Errorf("listing upgrades: %w", err)
	}
	pkgs := parseInst(out)
	image, err := p.ofImage()
	if err != nil {
		return nil, err
	}
	pkgs = slices.DeleteFunc(pkgs, func(pkg system.Package) bool { return image[pkg.Name] })
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Name < pkgs[j].Name })
	return pkgs, nil
}

// ofImage returns the packages that come with the image of a server that
// runs from a USB stick, and nil on any other server.
func (p *packages) ofImage() (map[string]bool, error) {
	data, err := os.ReadFile(p.h.path(system.StickPackagesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing the packages of the system image: %w", err)
	}
	names := map[string]bool{}
	for name := range strings.FieldsSeq(string(data)) {
		names[name] = true
	}
	return names, nil
}

func (p *packages) Upgrade(ctx context.Context, full bool) error {
	verb := "upgrade"
	if full {
		verb = "full-upgrade"
	}
	args := []string{verb, "-y", "-q", "-o", lockWait, "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold"}
	image, err := p.ofImage()
	if err != nil {
		return err
	}
	if image != nil {
		// Only what came on top of the image, and what that needs.
		pkgs, err := p.Upgradable(ctx, full)
		if err != nil || len(pkgs) == 0 {
			return err
		}
		args = append(append([]string{"install", "--only-upgrade", "--no-install-recommends"}, args[1:]...), "--")
		for _, pkg := range pkgs {
			args = append(args, pkg.Name)
		}
	}
	if _, err := p.h.run.Run(ctx, system.Command{Path: progAptGet, Args: args, Timeout: 2 * time.Hour}); err != nil {
		return fmt.Errorf("upgrading packages: %w", err)
	}
	return nil
}

func (p *packages) Held(ctx context.Context) ([]string, error) {
	out, err := p.h.exec(ctx, progAptMark, "showhold")
	if err != nil {
		return nil, fmt.Errorf("listing held packages: %w", err)
	}
	var names []string
	eachLine(out, func(line string) {
		if packageNamePattern.MatchString(line) {
			names = append(names, line)
		}
	})
	sort.Strings(names)
	return names, nil
}

// packageLocks are the files apt and dpkg lock while they change packages:
// apt and the like the first for all they do, dpkg the second for its own
// part.
var packageLocks = []string{"/var/lib/dpkg/lock-frontend", "/var/lib/dpkg/lock"}

// Changing implements system.PackageWatcher. It asks whether the locks could
// be had without taking them, so it is never in another's way.
func (p *packages) Changing(context.Context) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	locks := packageLocks
	if p.held != nil {
		locks = locks[1:]
	}
	for _, name := range locks {
		held, err := lockHeld(p.h.path(name))
		if err != nil || held {
			return held, err
		}
	}
	return false, nil
}

// Hold implements system.PackageWatcher with the lock that apt and dpkg take
// first. Either waits for it or gives up, as it does while the other has it.
func (p *packages) Hold(context.Context) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == nil {
		f, err := takeLock(p.h.path(packageLocks[0]))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.EROFS) {
			// There are no packages, or none that can change.
			return func() {}, nil
		}
		if err != nil {
			return nil, err
		}
		if busy, err := lockHeld(p.h.path(packageLocks[1])); err != nil || busy {
			f.Close()
			return nil, cmp.Or(err, system.ErrChanging)
		}
		p.held = f
	}
	p.holds++
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.holds--; p.holds == 0 {
			p.held.Close()
			p.held = nil
		}
	}), nil
}

// takeLock locks a file the way apt does, and makes it if it isn't there.
// ErrChanging says that another process has the lock. Closing the file gives
// it up.
func takeLock(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o640)
	if err != nil {
		return nil, err
	}
	err = unix.FcntlFlock(f.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK})
	if err == nil {
		return f, nil
	}
	f.Close()
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
		return nil, system.ErrChanging
	}
	return nil, &os.PathError{Op: "lock", Path: name, Err: err}
}

// lockHeld reports whether another process, or a program this one runs, has
// a lock on a file. Nobody has one on a file that isn't there.
func lockHeld(name string) (bool, error) {
	f, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	lock := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lock); err != nil {
		return false, &os.PathError{Op: "lock", Path: name, Err: err}
	}
	return lock.Type != unix.F_UNLCK, nil
}

func (p *packages) AddSource(ctx context.Context, src system.AptSource) error {
	rendered, err := src.Render()
	if err != nil {
		return err
	}
	f := &files{p.h}
	// The key and the pin go first, so apt never sees the source without them.
	for _, file := range []struct {
		path string
		data []byte
	}{{rendered.KeyPath, rendered.Key}, {rendered.PrefsPath, rendered.Prefs}, {rendered.SourcesPath, rendered.Sources}} {
		if err := os.MkdirAll(p.h.path(path.Dir(file.path)), 0o755); err != nil {
			return mapErr("add source", file.path, err)
		}
		if err := f.WriteFile(ctx, file.path, file.data, 0o644, system.Owner{}); err != nil {
			return err
		}
	}
	return nil
}

var sourceNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9.-]{0,62}$`)

func (p *packages) RemoveSource(ctx context.Context, name string) error {
	if !sourceNamePattern.MatchString(name) {
		return fmt.Errorf("apt source name %q: %w", name, system.ErrInvalid)
	}
	stem := "racksail-" + name
	f := &files{p.h}
	if err := f.Remove(ctx, path.Join(system.AptSourceDir, stem+".sources")); err != nil {
		return err
	}
	for _, extra := range []string{path.Join(system.AptKeyDir, stem+".asc"), path.Join(system.AptPrefsDir, stem+".pref")} {
		if err := f.Remove(ctx, extra); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
	}
	return nil
}

func (p *packages) Sources(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir(p.h.path(system.AptSourceDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), "racksail-")
		if ok && strings.HasSuffix(name, ".sources") {
			out = append(out, strings.TrimSuffix(name, ".sources"))
		}
	}
	sort.Strings(out)
	return out, nil
}
