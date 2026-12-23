package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// The agent's policy: what file, unit and package operations may touch. The
// core lists Racksail's own locations; modules extend the lists from init
// functions for the services they manage. The lists are fixed once the
// binary starts, so a compromised panel can't widen them.
var policy = struct {
	sync.RWMutex
	writeRoots []string
	readRoots  []string
	units      []string
	aptSources map[string]system.AptSource
	// signingKeys are vendors' armored OpenPGP keys by name.
	signingKeys map[string][]byte
	// rendered are units modules' operations render themselves.
	rendered []string
	// guarded are directories only their modules' own operations change
	// (Guard and GuardFiles).
	guarded []string
	// checked are the guarded directories of files their modules check,
	// rather than of releases (GuardFiles).
	checked []string
	// private are directories of secrets made on the server, which no
	// operation reaches by path but those that keep the server's data
	// (KeepPrivate).
	private []string
	// pinned are the archives InstallArchive may unpack into a guarded
	// directory (PinArchive), by pinKey.
	pinned map[string]bool
	// releases are where those archives unpack, the only directories a
	// line's link in a guarded directory may point at.
	releases map[string]bool
}{
	writeRoots:  slices.Clone(platformRoots),
	units:       []string{"racksail*", "systemd-networkd.service", "systemd-timesyncd.service", "nftables.service"},
	aptSources:  map[string]system.AptSource{},
	signingKeys: map[string][]byte{},
	pinned:      map[string]bool{},
	releases:    map[string]bool{},
}

// platformRoots are the core's write roots, which the installer and the
// agent's own unit make with the owners and modes Racksail's services rely
// on: /run/racksail, for one, holds the agent's socket and those systemd
// makes for the panel and the edge, which whoever owned it could swap.
// Only the agent's own process changes them; for anyone else EnsureDir
// makes a missing one root's and leaves an existing one as it is.
var platformRoots = []string{
	system.ConfigDir, system.StateDir, "/var/lib/racksail-db", "/srv/racksail", "/opt/racksail",
	system.RunDir, system.DataDisksDir, "/var/log/racksail", SnapshotDir,
}

// agentOnly are the agent's own: its state, its audit trail and the
// snapshots of the system's subvolumes. No operation reaches them by path,
// whatever roots modules add, so the panel can neither rewrite the record
// of what it did nor read what the system keeps from it through a
// snapshot.
var agentOnly = []string{system.AgentStateDir, system.AgentLogDir, SystemSnapshotDir}

// accountsArea is where accounts keep their data; it may move to a data
// disk of its own.
const accountsArea = "/srv/racksail"

// AllowWrite lets file operations write below root, such as /etc/knot for
// the DNS module. Call it from an init function.
func AllowWrite(root string) { allow(&policy.writeRoots, root) }

// AllowRead lets file operations read below root.
func AllowRead(root string) { allow(&policy.readRoots, root) }

// AllowUnit lets unit operations control units matching the glob pattern,
// such as "knot.service" or "php*-fpm.service".
func AllowUnit(pattern string) { allow(&policy.units, pattern) }

// RenderUnit marks a racksail-* unit as one a module's operation renders
// itself from typed input, as the agent renders Racksail's own units, such
// as a service that runs as the panel's user: the panel can neither write
// it nor adjust it with drop-ins or resource limits. Call it from an init
// function.
func RenderUnit(name string) { allow(&policy.rendered, name) }

// Guard keeps a directory of releases below the write roots from the
// generic file operations: software root runs, such as
// /opt/racksail/runtimes/restic. The configuration of a daemon that runs
// as root what it names is no write root at all. Only the module's own
// operations, which check what they write, put anything in it, with
// WriteGuarded or from an archive pinned with PinArchive; the generic
// operations may only read what is there, remove a release or the whole
// directory, link a line to a release the binary pins and make directories
// root's. The directories that hold it can't be replaced or handed to
// anyone but root either. Call it from an init function.
func Guard(dir string) {
	if err := cleanAbs(dir); err != nil || dir == "/" {
		registry.Lock()
		registry.errs = append(registry.errs, fmt.Errorf("agent: guarded directory %q must be absolute, clean and not /", dir))
		registry.Unlock()
		return
	}
	allow(&policy.guarded, dir)
}

// GuardFiles keeps a directory of files its module checks, such as the
// keys releases are checked with, as Guard keeps releases, except that
// the generic operations remove nothing inside it and link nothing there:
// what it holds is a file at a time, each one root reads, so only the
// module's own operations change any of it. They may still remove the
// whole directory. Call it from an init function.
func GuardFiles(dir string) {
	Guard(dir)
	if cleanAbs(dir) == nil && dir != "/" {
		allow(&policy.checked, dir)
	}
}

// KeepPrivate keeps a directory below the write roots that holds secrets
// made on the server, such as a VPN's private keys a service reads from
// there, from every operation's path, so the panel's file operations can
// neither read them nor put others in their place: nothing reads, writes,
// removes or links anything at or in it, nothing writes or copies a
// directory that holds it, and the directories that hold it stay root's.
// Its module's own operations reach it through env.System.Files, and those
// that keep the server's data and put it back, as backups do, with
// CheckReadPrivate and CheckWritePrivate. Backups keep it encrypted with
// the backup key, which the panel holds, so whoever holds that key can
// read it there; a restore puts back only what it restored itself, never
// what the panel staged. Call it from an init function.
func KeepPrivate(dir string) {
	if err := cleanAbs(dir); err != nil || dir == "/" {
		registry.Lock()
		registry.errs = append(registry.errs, fmt.Errorf("agent: private directory %q must be absolute, clean and not /", dir))
		registry.Unlock()
		return
	}
	allow(&policy.private, dir)
}

// PinArchive lets InstallArchive unpack an archive into a guarded
// directory: exactly this download, checked the same way and unpacked into
// the same place, so the panel can name a release root runs but never
// supply one. Call it from an init function.
func PinArchive(a system.Archive) {
	err := a.Validate()
	switch {
	case err != nil:
	case guardOf(a.Dest) == unguarded:
		err = fmt.Errorf("%s isn't a guarded directory", a.Dest)
	case checkedFiles(a.Dest):
		err = fmt.Errorf("%s holds files its module checks, not releases", a.Dest)
	}
	if err != nil {
		registry.Lock()
		registry.errs = append(registry.errs, fmt.Errorf("agent: pinned archive %s: %w", a.URL, err))
		registry.Unlock()
		return
	}
	policy.Lock()
	defer policy.Unlock()
	policy.pinned[pinKey(a)] = true
	policy.releases[a.Dest] = true
}

// pinnedRelease reports whether dir is where a pinned archive unpacks.
func pinnedRelease(dir string) bool {
	policy.RLock()
	defer policy.RUnlock()
	return policy.releases[dir]
}

// checkedFiles reports whether p is or is inside a directory GuardFiles
// keeps.
func checkedFiles(p string) bool {
	policy.RLock()
	defer policy.RUnlock()
	return under(p, policy.checked)
}

// pinKey is an archive as the panel would name it, without the key the
// agent resolves.
func pinKey(a system.Archive) string {
	if a.Signature != nil {
		s := *a.Signature
		s.PublicKey = nil
		a.Signature = &s
	}
	b, _ := json.Marshal(a)
	return string(b)
}

// pinnedArchive reports whether an archive is one PinArchive allowed.
func pinnedArchive(a system.Archive) bool {
	policy.RLock()
	defer policy.RUnlock()
	return policy.pinned[pinKey(a)]
}

// RegisterAptSource adds a vendor repository the agent may enable. The
// panel can only refer to registered sources by name, so it can never add a
// repository the binary doesn't know about.
//
// The sources are built into the binary, so test binaries check them and
// the binary doesn't: checking one compiles patterns every process would
// keep.
func RegisterAptSource(src system.AptSource) {
	policy.Lock()
	defer policy.Unlock()
	if testing.Testing() {
		if err := src.Validate(); err != nil {
			registry.Lock()
			registry.errs = append(registry.errs, fmt.Errorf("agent: apt source %s: %w", src.Name, err))
			registry.Unlock()
			return
		}
	}
	policy.aptSources[src.Name] = src
}

// RegisterSigningKey adds a vendor's armored OpenPGP public key that
// archive signatures may be checked against. Like apt sources, the panel
// names keys and never supplies them.
//
// The keys are built into the binary, so test binaries check each key and
// its name and the binary doesn't: reading a key checks its signatures,
// which for Node.js's release keys takes some 7 MB in every process the
// binary starts. The key is kept as it is given, so it mustn't change.
func RegisterSigningKey(name string, armored []byte) {
	policy.Lock()
	defer policy.Unlock()
	if testing.Testing() {
		_, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
		if err == nil && !signingKeyPattern.MatchString(name) {
			err = fmt.Errorf("the name must be lowercase letters, digits, dots and dashes")
		}
		if err != nil {
			registry.Lock()
			registry.errs = append(registry.errs, fmt.Errorf("agent: signing key %s: %w", name, err))
			registry.Unlock()
			return
		}
	}
	policy.signingKeys[name] = armored
}

var signingKeyPattern = lazyregexp.New(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// signingKey returns a registered key.
func signingKey(name string) ([]byte, bool) {
	policy.RLock()
	defer policy.RUnlock()
	key, ok := policy.signingKeys[name]
	return key, ok
}

func allow(list *[]string, entry string) {
	policy.Lock()
	defer policy.Unlock()
	if !slices.Contains(*list, entry) {
		*list = append(*list, entry)
	}
}

func cleanAbs(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) {
		return fmt.Errorf("path %q must be absolute and clean", p)
	}
	return nil
}

func under(p string, roots []string) bool {
	for _, r := range roots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// ServersData reports whether p is or is inside the folder a pool keeps the
// data of a server that runs from a USB stick in, one that was set aside, or
// a snapshot's copy of either. All of it has a place of its own, such as
// /var/lib/racksail, with rules of its own, which a path through the pool
// would get around.
func ServersData(p string) bool {
	rest, ok := strings.CutPrefix(p, system.DataDisksDir+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	if len(parts) > 5 && parts[1] == ".snapshots" && parts[2] == "racksail" {
		// A label's directory has a snapshot of all that lies on the pool.
		parts = parts[4:]
	}
	return len(parts) > 1 && usb.IsData(parts[1])
}

// reserved reports whether p is, is inside or holds one of the agent's own
// locations, or is or is inside a folder of the server's own data on a pool.
func reserved(p string) bool {
	if p == "/" || ServersData(p) {
		return true
	}
	for _, r := range agentOnly {
		if p == r || strings.HasPrefix(p, r+"/") || strings.HasPrefix(r, p+"/") {
			return true
		}
	}
	return false
}

// guardRelation is how a path stands to the guarded directories.
type guardRelation int

const (
	unguarded guardRelation = iota
	// holdsGuarded is a directory a guarded one is in.
	holdsGuarded
	// atGuarded is a guarded directory itself.
	atGuarded
	// inGuarded is inside a guarded directory.
	inGuarded
)

// guardOf returns how p stands to the guarded directories, the closest
// relation winning.
func guardOf(p string) guardRelation {
	policy.RLock()
	defer policy.RUnlock()
	rel := unguarded
	for _, g := range policy.guarded {
		switch {
		case strings.HasPrefix(p, g+"/"):
			return inGuarded
		case p == g:
			rel = atGuarded
		case rel == unguarded && (p == "/" || strings.HasPrefix(g, p+"/")):
			rel = holdsGuarded
		}
	}
	return rel
}

func errGuarded(p string) error {
	return fmt.Errorf("%s is guarded: root runs or reads what is there, so only its module's own operations change it", p)
}

// isPrivate reports whether p is or is inside a directory KeepPrivate
// keeps.
func isPrivate(p string) bool {
	policy.RLock()
	defer policy.RUnlock()
	return under(p, policy.private)
}

// holdsPrivate reports whether p is, is inside or holds a directory
// KeepPrivate keeps, which writing or copying p as a whole would reach.
func holdsPrivate(p string) bool {
	policy.RLock()
	defer policy.RUnlock()
	for _, d := range policy.private {
		if p == d || strings.HasPrefix(p, d+"/") || p == "/" || strings.HasPrefix(d, p+"/") {
			return true
		}
	}
	return false
}

func errPrivate(p string) error {
	return fmt.Errorf("%s is or holds a directory of secrets made on the server, which only its module's own operations and backups reach", p)
}

// rootsOnly reports whether a file or directory with this owner and mode
// is one only root can change, as everything in a guarded directory is.
func rootsOnly(mode Mode, owner system.Owner) bool {
	return (owner.User == "" || owner.User == "root") && mode&0o022 == 0
}

// checkManaged validates a path below the write roots that isn't the
// agent's own, or at or in a private directory.
func checkManaged(p string) error { return managed(p, false) }

// managed is checkManaged, which lets private directories through when
// private is set.
func managed(p string, private bool) error {
	if err := cleanAbs(p); err != nil {
		return err
	}
	if reserved(p) {
		return fmt.Errorf("%s is the agent's own", p)
	}
	if !private && isPrivate(p) {
		return errPrivate(p)
	}
	policy.RLock()
	defer policy.RUnlock()
	if !under(p, policy.writeRoots) {
		return fmt.Errorf("%s is outside the locations Racksail manages", p)
	}
	return nil
}

// checkWrite validates a path an operation will change: one it manages,
// away from the guarded and the private directories.
func checkWrite(p string) error { return writable(p, false) }

// writable is checkWrite, which lets private directories through when
// private is set.
func writable(p string, private bool) error {
	if err := managed(p, private); err != nil {
		return err
	}
	if guardOf(p) != unguarded {
		return errGuarded(p)
	}
	if !private && holdsPrivate(p) {
		return errPrivate(p)
	}
	return nil
}

// checkRead validates a path an operation will read.
func checkRead(p string) error { return readable(p, false) }

// readable is checkRead, which lets private directories through when
// private is set.
func readable(p string, private bool) error {
	if err := cleanAbs(p); err != nil {
		return err
	}
	if reserved(p) {
		return fmt.Errorf("%s is the agent's own", p)
	}
	if !private && isPrivate(p) {
		return errPrivate(p)
	}
	policy.RLock()
	defer policy.RUnlock()
	if !under(p, policy.writeRoots) && !under(p, policy.readRoots) {
		return fmt.Errorf("%s is outside the locations Racksail reads", p)
	}
	return nil
}

// CheckRead validates a path a module's operation reads, or hands to a
// program that reads it, as the core's operations do theirs: inside the
// locations Racksail manages or reads, and never the agent's own or a
// private directory.
func CheckRead(p string) error { return checkRead(p) }

// CheckWrite validates a path a module's operation changes.
func CheckWrite(p string) error { return checkWrite(p) }

// CheckReadPrivate is CheckRead for a module's operation that keeps the
// server's data, as a backup does, which takes the private directories
// along with the rest.
func CheckReadPrivate(p string) error { return readable(p, true) }

// CheckWritePrivate is CheckWrite for a module's operation that puts the
// server's data back, as a restore does, private directories included.
func CheckWritePrivate(p string) error { return writable(p, true) }

// IsPrivate reports whether p is or is inside a directory KeepPrivate
// keeps.
func IsPrivate(p string) bool { return isPrivate(p) }

// ReachesPrivate reports whether p is, is inside or holds a directory
// KeepPrivate keeps, which writing or copying p as a whole reaches.
func ReachesPrivate(p string) bool { return holdsPrivate(p) }

// PrivateParts lists what of the tree at p is private: p itself when it
// is or is inside a directory KeepPrivate keeps, and otherwise the private
// directories inside it, outermost only. A restore puts those back only as
// the backup itself holds them.
func PrivateParts(p string) []string {
	policy.RLock()
	defer policy.RUnlock()
	if under(p, policy.private) {
		return []string{p}
	}
	var inside []string
	for _, d := range policy.private {
		if p == "/" || strings.HasPrefix(d, p+"/") {
			inside = append(inside, d)
		}
	}
	var out []string
	for _, d := range inside {
		if !slices.ContainsFunc(inside, func(o string) bool { return strings.HasPrefix(d, o+"/") }) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// Beneath returns the view of files a module's operation on p works
// through: everything below p's managed root, reached without following a
// symbolic link.
func Beneath(env *Env, p string, read bool) (system.Files, error) { return beneath(env, p, read) }

// CheckNoSymlinks refuses a path that is or passes through a symbolic link
// below its managed root, for a module's operation that hands the path to
// a program.
func CheckNoSymlinks(ctx context.Context, env *Env, p string) error {
	return checkNoSymlinks(ctx, env, p)
}

// isWriteRoot reports whether p is one of the roots themselves, which must
// never be removed.
func isWriteRoot(p string) bool {
	policy.RLock()
	defer policy.RUnlock()
	return slices.Contains(policy.writeRoots, p)
}

// managedRoot returns the longest root of the policy that holds p: a write
// root, or for reads a read root too.
func managedRoot(p string, read bool) (string, bool) {
	if reserved(p) {
		return "", false
	}
	policy.RLock()
	defer policy.RUnlock()
	best := ""
	consider := func(roots []string) {
		for _, r := range roots {
			if (p == r || strings.HasPrefix(p, r+"/")) && len(r) > len(best) {
				best = r
			}
		}
	}
	consider(policy.writeRoots)
	if read {
		consider(policy.readRoots)
	}
	return best, best != ""
}

// beneathRoot returns the view of files an operation on p works through:
// everything below p's managed root, reached without following a symbolic
// link, so a link an account plants in its own directory can't send a read
// or a write the agent does as root anywhere else.
func beneathRoot(files system.Files, p string, read bool) (system.Files, error) {
	root, ok := managedRoot(p, read)
	if !ok {
		return nil, fmt.Errorf("%s is outside the locations Racksail manages: %w", p, system.ErrInvalid)
	}
	return files.Beneath(root), nil
}

// beneath is beneathRoot for an operation's environment. Nothing is
// written through it at, inside or above a guarded directory: the
// operations allowed there say so themselves.
func beneath(env *Env, p string, read bool) (system.Files, error) {
	if !read && guardOf(p) != unguarded {
		return nil, fmt.Errorf("%w: %w", errGuarded(p), system.ErrInvalid)
	}
	return beneathRoot(env.System.Files, p, read)
}

// checkNoSymlinks refuses a path that is or passes through a symbolic link
// below its managed root, for operations that hand a path to a program,
// such as btrfs, rather than work on it themselves. A path that doesn't
// exist is left for the operation to report.
//
// Modules' operations check the paths they hand to their programs the same
// way, with CheckRead, CheckWrite, Beneath and CheckNoSymlinks, or
// CheckReadPrivate and CheckWritePrivate.
func checkNoSymlinks(ctx context.Context, env *Env, p string) error {
	files, err := beneath(env, p, true)
	if err != nil {
		return err
	}
	info, err := files.Stat(ctx, p)
	switch {
	case errors.Is(err, system.ErrNotFound):
		return nil
	case err != nil:
		return err
	case info.IsSymlink():
		return fmt.Errorf("%s is a symbolic link, which isn't followed here: %w", p, system.ErrInvalid)
	}
	return nil
}

func unitAllowed(name string) bool {
	policy.RLock()
	defer policy.RUnlock()
	for _, pattern := range policy.units {
		if ok, _ := path.Match(pattern, name); ok {
			return true
		}
		// Instances of allowed templates are allowed too.
		if at := strings.IndexByte(name, '@'); at > 0 {
			template := name[:at+1] + name[strings.LastIndexByte(name, '.'):]
			if ok, _ := path.Match(pattern, template); ok {
				return true
			}
		}
	}
	return false
}

func checkUnit(name string) error {
	if !system.ValidUnitName(name) {
		return fmt.Errorf("%q is not a unit name", name)
	}
	if !unitAllowed(name) {
		return fmt.Errorf("unit %s isn't one Racksail manages", name)
	}
	return nil
}

// systemUnits are the root-running units Racksail controls but whose
// configuration it renders itself, from typed input: networkd, the clock
// and the firewall. Neither drop-ins nor resource limits reach them, so a
// compromised panel can't change what they run, as whom or with which
// limits and dependencies.
var systemUnits = []string{"systemd-networkd.service", "systemd-timesyncd.service", "nftables.service"}

// agentRenderedUnit reports whether a unit is one the agent writes itself
// from typed input, never from content the panel supplies: Racksail's
// platform units (InstallPlatformUnits), the add-on service family
// (EnsureAddonService), which runs with a token credential, and the units
// modules' operations render (RenderUnit).
func agentRenderedUnit(name string) bool {
	if system.IsPlatformUnit(name) || strings.HasPrefix(name, "racksail-addon@") {
		return true
	}
	policy.RLock()
	defer policy.RUnlock()
	return slices.Contains(policy.rendered, name)
}

// checkAdjustableUnit validates a unit the panel adjusts, with a drop-in or
// by freezing what it runs: a unit Racksail manages, but never a unit the
// agent renders itself or a root-running system service.
func checkAdjustableUnit(name string) error {
	if err := checkUnit(name); err != nil {
		return err
	}
	// systemd also reads <prefix>-.<type>.d/ for every unit whose name starts
	// with that prefix (systemd.unit(5)), so a drop-in for racksail-.service,
	// racksail-.slice or -.service would reach the agent, the panel, the edge,
	// the add-on instances and the root system services all at once. A real
	// unit never ends its name part in a dash, so such a target only ever
	// widens a drop-in's reach.
	if dashPrefixUnit(name) {
		return fmt.Errorf("unit %s is a prefix that a drop-in would apply to every unit under it, not a single unit", name)
	}
	if agentRenderedUnit(name) || slices.Contains(systemUnits, name) {
		return fmt.Errorf("unit %s is one of Racksail's own or a system service, which the panel can't adjust", name)
	}
	return nil
}

// dashPrefixUnit reports whether name is a systemd dash-prefix (or type-wide)
// drop-in target: the part before the type suffix ends in '-'. A drop-in for
// such a name applies to every unit whose name starts with that prefix.
func dashPrefixUnit(name string) bool {
	return strings.HasSuffix(strings.TrimSuffix(name, path.Ext(name)), "-")
}

// checkOwnedUnit validates the name of a unit Racksail installs: racksail-*
// units, and mount units for Racksail's own locations.
func checkOwnedUnit(name string) error {
	if !system.ValidUnitName(name) {
		return fmt.Errorf("%q is not a unit name", name)
	}
	isMount := strings.HasSuffix(name, ".mount") || strings.HasSuffix(name, ".automount")
	switch {
	case strings.HasPrefix(name, "racksail"):
	case isMount && (strings.HasPrefix(name, "mnt-racksail") || strings.HasPrefix(name, "srv-racksail")):
	default:
		return fmt.Errorf("unit %s must be named racksail-*", name)
	}
	return nil
}

// unitRules are what the policy adds to the system layer's checks of unit
// files and drop-ins: the units Racksail manages may be named as
// dependencies, and mounts go where filesystems may be mounted.
func unitRules() system.UnitRules {
	return system.UnitRules{
		Dependency: unitAllowed,
		MountPoint: func(p string) bool { return checkMountPoint(p) == nil },
	}
}

// checkUnitFile validates a unit file written for the panel and returns
// what is left to check against the machine: who a service runs as and
// what a mount unit mounts. Racksail's own units are rendered by the agent
// itself, so they can't be written this way.
func checkUnitFile(name string, content []byte) (system.CheckedUnit, error) {
	if err := checkOwnedUnit(name); err != nil {
		return system.CheckedUnit{}, err
	}
	if agentRenderedUnit(name) {
		return system.CheckedUnit{}, fmt.Errorf("unit %s is one the agent renders itself; the panel doesn't supply its content", name)
	}
	if len(content) > 1<<20 {
		return system.CheckedUnit{}, fmt.Errorf("unit %s is larger than 1 MiB", name)
	}
	return system.CheckUnitFile(name, content, unitRules())
}

// serviceUsers are the users a service written for the panel may run as:
// accounts, and Racksail's own service users other than the platform's.
// The user and its groups must not be privileged, since membership in the
// racksail group alone reaches the agent's socket.
func checkServiceUser(ctx context.Context, users system.Users, id system.UnitIdentity, check bool) error {
	if id.User == "" {
		return nil
	}
	groups, err := users.ListGroups(ctx)
	if err != nil {
		return err
	}
	// ownedGID reports whether a GID names a group Racksail owns: an account
	// group or a racksail-* group, never a privileged or unrelated system
	// group such as ssl-cert. A GID that names no group (root's 0 among them)
	// isn't owned.
	ownedGID := func(gid int) bool {
		for _, g := range groups {
			if g.GID == gid {
				return ownedGroup(g)
			}
		}
		return false
	}
	u, err := users.LookupUser(ctx, id.User)
	switch {
	case errors.Is(err, system.ErrNotFound) && id.Dynamic:
		// systemd allocates the user when the service starts; a static
		// user of the same name would be used instead, so there must be
		// none.
		if !strings.HasPrefix(id.User, "racksail-") {
			return fmt.Errorf("a dynamic user's name must start with racksail-, not %s", id.User)
		}
	case errors.Is(err, system.ErrNotFound) && check:
		// An earlier step of the plan creates the user.
	case err != nil:
		return fmt.Errorf("the service's user %s: %w", id.User, err)
	case id.Dynamic:
		return fmt.Errorf("%s exists, so systemd would run the service as that user instead of a dynamic one", id.User)
	default:
		account := accountUser(u)
		service := u.System && strings.HasPrefix(u.Name, "racksail-") && !slices.Contains(platformUsers, u.Name)
		switch {
		case strings.HasPrefix(u.Name, "racksail-") && !service:
			// The unit's checks spare a racksail-* user the account sandbox,
			// so only one of Racksail's own system users may carry the name.
			return fmt.Errorf("user %s is named like one of Racksail's service users but isn't one", u.Name)
		case !account && !service:
			return fmt.Errorf("user %s isn't an account or one of Racksail's service users", u.Name)
		}
		if !ownedGID(u.GID) {
			return fmt.Errorf("user %s's primary group isn't an account's or one of Racksail's, so the service won't run as it", u.Name)
		}
		for _, g := range u.Groups {
			if slices.Contains(privilegedGroups, g) {
				return fmt.Errorf("user %s is in the privileged group %s", u.Name, g)
			}
		}
	}
	if id.Group == "" {
		return nil
	}
	if slices.Contains(privilegedGroups, id.Group) {
		return fmt.Errorf("group %s is privileged", id.Group)
	}
	g, err := users.LookupGroup(ctx, id.Group)
	switch {
	case errors.Is(err, system.ErrNotFound) && (id.Dynamic || check):
	case err != nil:
		return fmt.Errorf("the service's group %s: %w", id.Group, err)
	case !ownedGroup(g):
		return fmt.Errorf("group %s isn't an account's or one of Racksail's service groups", id.Group)
	}
	return nil
}

// platformUsers are the platform's own users, which no unit written for
// the panel runs as.
var platformUsers = []string{"racksail", "racksail-edge"}

var accountNamePattern = lazyregexp.New(`^[a-z_][a-z0-9_-]{0,31}$`)

func checkAccountName(kind, name string) error {
	if !accountNamePattern.MatchString(name) {
		return fmt.Errorf("%s name %q must be lowercase letters, digits, '-' or '_', starting with a letter", kind, name)
	}
	return nil
}

// privilegedGroups are root-equivalent; Racksail never adds anyone to them.
var privilegedGroups = []string{
	"root", "sudo", "adm", "shadow", "disk", "docker", "incus-admin", "incus", "lxd", "libvirt", "kvm",
	"systemd-journal", "staff", "wheel", "racksail", "racksail-edge",
}

// systemNames are the users and groups a Debian 13 server has from the
// start or gets from the packages Racksail installs, such as postgres,
// ssl-cert or www-data. useradd makes a group named after each new user,
// and a package that finds its user or group already there adopts it with
// whoever is in it, so an account that took one of these names first would
// get the package's rights, such as reading the private keys in
// /etc/ssl/private or every database as postgres.
var systemNames = []string{
	// base-passwd and the base system.
	"daemon", "bin", "sys", "sync", "games", "man", "lp", "mail", "news", "uucp", "proxy", "www-data", "backup",
	"list", "irc", "gnats", "nobody", "tty", "kmem", "dialout", "fax", "voice", "cdrom", "floppy", "tape", "audio",
	"dip", "operator", "src", "utmp", "video", "sasl", "plugdev", "users", "nogroup", "input", "render", "sgx",
	"netdev", "crontab", "messagebus", "polkitd", "tss", "uuidd", "lpadmin", "_apt", "_ssh", "sshd", "statd", "_rpc",
	"systemd-network", "systemd-resolve", "systemd-timesync", "systemd-coredump", "systemd-oom",
	// The web, mail, DNS, database, container, VM, share and home software
	// of decisions S2 to S11.
	"ssl-cert", "postfix", "postdrop", "opendkim", "opendmarc", "dovecot", "dovenull", "cyrus", "_rspamd", "rspamd",
	"clamav", "redis", "valkey", "memcache", "mysql", "postgres", "knot", "bind", "unbound", "dnsmasq",
	"podman", "libvirt-qemu", "libvirt-dnsmasq", "swtpm", "samba", "sambashare", "nut", "ntpsec", "_chrony",
	"headscale",
}

// ReservedName reports whether a new account, or an account's group, can't
// take name: a privileged group's, or a user's or group's the system has or
// may get. The agent refuses them, and the panel asks so it can say so
// before anything is planned.
func ReservedName(name string) bool {
	return slices.Contains(privilegedGroups, name) || slices.Contains(systemNames, name)
}

var allowedShells = []string{"/usr/sbin/nologin", "/bin/false", "/usr/bin/false", "/bin/bash", "/usr/bin/bash", "/bin/sh", "/usr/bin/git-shell"}

func checkOwner(o system.Owner) error {
	if o.User != "" {
		if err := checkAccountName("user", o.User); err != nil {
			return err
		}
	}
	if o.Group != "" {
		if err := checkAccountName("group", o.Group); err != nil {
			return err
		}
	}
	return nil
}

// Mode is a permission mode written in octal, such as "0644".
type Mode uint32

// MarshalText writes the mode in octal.
func (m Mode) MarshalText() ([]byte, error) { return []byte(fmt.Sprintf("%04o", uint32(m))), nil }

// UnmarshalText reads an octal mode.
func (m *Mode) UnmarshalText(b []byte) error {
	v, err := strconv.ParseUint(string(b), 8, 32)
	if err != nil || v > 0o7777 {
		return fmt.Errorf("mode %q must be octal, such as 0644", b)
	}
	*m = Mode(v)
	return nil
}

// FileMode converts the mode to io/fs bits.
func (m Mode) FileMode() fs.FileMode {
	mode := fs.FileMode(m & 0o777)
	if m&0o1000 != 0 {
		mode |= fs.ModeSticky
	}
	return mode
}

// checkFileMode refuses set-user-ID and set-group-ID bits, which would let a
// file run with someone else's rights.
func checkFileMode(m Mode, dir bool) error {
	if m&0o6000 != 0 {
		return fmt.Errorf("mode %04o has set-user-ID or set-group-ID bits", uint32(m))
	}
	if m&0o1000 != 0 && !dir {
		return fmt.Errorf("mode %04o sets the sticky bit on a file", uint32(m))
	}
	return nil
}
