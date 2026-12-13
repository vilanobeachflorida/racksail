package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// confinedView is what a run of one of root's confined units sees of the
// machine, as systemd sets its namespace up from the unit: a root
// directory of its own, empty but for the mount points made in it, the
// paths the unit binds there from the machine, empty file systems where it
// mounts them, and the kernel's own file systems, which these tests don't
// look into. A bind of a directory the root is in shows the root there
// again, as systemd was making it: the run's own view once more, which
// systemd makes read-only only once every mount is made.
type confinedView struct {
	files system.Files
	// binds are where the view shows the machine's files, each from where
	// its source leads on the machine.
	binds  map[string]string
	empty  []string
	kernel []string
}

// errLeadsToKernel is what resolving a path in a view says when the path
// leads into the kernel's own file systems.
var errLeadsToKernel = errors.New("leads into the kernel's file systems")

// readConfinedView builds the view of a run of unit, refusing a unit that
// runs in the machine's own root directory.
func readConfinedView(t *testing.T, files system.Files, unit []byte) confinedView {
	t.Helper()
	ctx := context.Background()
	v := confinedView{files: files, binds: map[string]string{}}
	values := map[string][]string{}
	for _, line := range strings.Split(string(unit), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			values[key] = append(values[key], value)
		}
	}
	if len(values["RootDirectory"]) != 1 || values["RootDirectory"][0] != system.ConfinedRoot {
		t.Fatalf("the run sees the machine's own root, not one of its own:\n%s", unit)
	}
	for _, key := range []string{"ReadWritePaths", "ReadOnlyPaths"} {
		for _, value := range values[key] {
			for _, entry := range strings.Fields(value) {
				// Without +, the path is the machine's, outside the run's root.
				if !strings.HasPrefix(strings.TrimPrefix(entry, "-"), "+") {
					t.Fatalf("%s=%s names the machine's path, outside the run's root:\n%s", key, entry, unit)
				}
			}
		}
	}
	for _, key := range []string{"BindPaths", "BindReadOnlyPaths"} {
		for _, value := range values[key] {
			for _, entry := range strings.Fields(value) {
				src, optional := strings.CutPrefix(entry, "-")
				if strings.Contains(src, ":") {
					t.Fatalf("%s binds %s elsewhere than at its own path", key, entry)
				}
				where, err := v.onMachine(ctx, src)
				switch {
				case err != nil && optional:
					continue
				case err != nil:
					t.Fatalf("%s binds %s, which isn't on the machine: %v", key, src, err)
				}
				v.binds[src] = where
			}
		}
	}
	for _, value := range values["TemporaryFileSystem"] {
		for _, entry := range strings.Fields(value) {
			p, _, _ := strings.Cut(entry, ":")
			v.empty = append(v.empty, p)
		}
	}
	for _, value := range values["InaccessiblePaths"] {
		for _, entry := range strings.Fields(value) {
			// Without +, the path is the machine's, outside the run's root.
			if p, ok := strings.CutPrefix(strings.TrimPrefix(entry, "-"), "+"); ok {
				v.empty = append(v.empty, p)
			}
		}
	}
	if slices.Contains(values["MountAPIVFS"], "yes") {
		v.kernel = append(v.kernel, "/proc", "/sys", "/dev")
		v.empty = append(v.empty, "/run")
	}
	if slices.Contains(values["PrivateTmp"], "yes") {
		v.empty = append(v.empty, "/tmp", "/var/tmp")
	}
	// systemd makes the runtime directories as the run starts and binds
	// the outermost ones there from the machine.
	for _, value := range values["RuntimeDirectory"] {
		for _, dir := range strings.Fields(value) {
			if err := files.Mkdir(ctx, "/run/"+dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				t.Fatal(err)
			}
			top, _, _ := strings.Cut(dir, "/")
			v.binds["/run/"+top] = "/run/" + top
		}
	}
	return v
}

// onMachine follows a path on the machine, every link on the way included.
func (v confinedView) onMachine(ctx context.Context, p string) (string, error) {
	cur, rest := "/", strings.Split(strings.Trim(p, "/"), "/")
	for hops := 0; len(rest) > 0; {
		c := rest[0]
		rest = rest[1:]
		next := path.Join(cur, c)
		info, err := v.files.Stat(ctx, next)
		if err != nil {
			return "", err
		}
		if !info.IsSymlink() {
			cur = next
			continue
		}
		if hops++; hops > 40 {
			return "", fmt.Errorf("%s: too many links", p)
		}
		if path.IsAbs(info.Target) {
			cur = "/"
		}
		rest = append(strings.Split(strings.Trim(info.Target, "/"), "/"), rest...)
	}
	return cur, nil
}

// mountOf is the mount of the view that holds p, by the path it is
// mounted at, and what kind it is: bind, empty, kernel or, for the run's
// root directory itself, root.
func (v confinedView) mountOf(p string) (at, kind string) {
	at, kind = "/", "root"
	consider := func(m, k string) {
		if (p == m || strings.HasPrefix(p, m+"/")) && (len(m) > len(at) || len(m) == len(at) && k == "empty") {
			at, kind = m, k
		}
	}
	for m := range v.binds {
		consider(m, "bind")
	}
	for _, m := range v.kernel {
		consider(m, "kernel")
	}
	for _, m := range v.empty {
		consider(m, "empty")
	}
	return at, kind
}

// holdsMountPoint reports whether a mount of the view is below p, so that
// systemd made p in the directory it is in.
func (v confinedView) holdsMountPoint(p string) bool {
	below := func(m string) bool { return p == "/" || strings.HasPrefix(m, p+"/") }
	for m := range v.binds {
		if below(m) {
			return true
		}
	}
	return slices.ContainsFunc(v.kernel, below) || slices.ContainsFunc(v.empty, below)
}

// resolve follows p in the view as the kernel would, link by link, and
// returns the file of the machine it leads to. A path that leads nowhere
// is system.ErrNotFound, and one that leads into the kernel's file systems
// errLeadsToKernel.
func (v confinedView) resolve(ctx context.Context, p string) (string, error) {
	cur, rest := "/", strings.Split(strings.Trim(p, "/"), "/")
	for hops := 0; len(rest) > 0; {
		c := rest[0]
		rest = rest[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			cur = path.Dir(cur)
			continue
		}
		next := path.Join(cur, c)
		at, kind := v.mountOf(next)
		switch kind {
		case "kernel":
			return "", fmt.Errorf("%s: %w", next, errLeadsToKernel)
		case "root", "empty":
			// Nothing is there but the mount points made in it.
			if next != at && !v.holdsMountPoint(next) {
				return "", fmt.Errorf("%s: %w", next, system.ErrNotFound)
			}
			cur = next
			continue
		}
		machine := v.binds[at] + strings.TrimPrefix(next, at)
		if inner, ok := strings.CutPrefix(machine, system.ConfinedRoot); ok && (inner == "" || inner[0] == '/') {
			cur = "/"
			rest = append(strings.Split(strings.Trim(inner, "/"), "/"), rest...)
			continue
		}
		info, err := v.files.Stat(ctx, machine)
		if err != nil {
			return "", err
		}
		if info.IsSymlink() {
			if hops++; hops > 40 {
				return "", fmt.Errorf("%s: too many links", p)
			}
			if path.IsAbs(info.Target) {
				cur = "/"
			}
			rest = append(strings.Split(strings.Trim(info.Target, "/"), "/"), rest...)
			continue
		}
		cur = next
	}
	at, kind := v.mountOf(cur)
	if kind != "bind" {
		return "", fmt.Errorf("%s is the run's own: %w", cur, system.ErrNotFound)
	}
	return v.binds[at] + strings.TrimPrefix(cur, at), nil
}

// withoutHidingTheRoot is unit with the root left in sight where the
// runtime directory systemd binds in holds it.
func withoutHidingTheRoot(t *testing.T, unit []byte) []byte {
	t.Helper()
	hiding := []byte("InaccessiblePaths=+" + system.ConfinedRoot + " ")
	if !bytes.Contains(unit, hiding) {
		t.Fatalf("the run's root is in sight in its runtime directory:\n%s", unit)
	}
	return bytes.Replace(unit, hiding, []byte("InaccessiblePaths="), 1)
}

// programIn makes sure the machine has the program name in /usr/bin, and
// /bin is the link to it that it is on Debian, which a run binds before
// its runtime directory, so the root shows it there.
func programIn(t *testing.T, files system.Files, name string) {
	t.Helper()
	ctx := context.Background()
	if _, err := files.Stat(ctx, "/bin"); errors.Is(err, system.ErrNotFound) {
		if err := files.Symlink(ctx, "usr/bin", "/bin"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := files.Stat(ctx, "/usr/bin/"+name); err == nil {
		return
	}
	if err := files.WriteFile(ctx, "/usr/bin/"+name, []byte("\x7fELF"), 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// The cache mover runs rsync as root on the cache's directory, which the
// file operations can swap, after EnsureMover checked it, for a link into
// an account's files, where the account links on wherever it likes: rsync
// would then move root's files onto the pool's disks, where the panel
// reads them. The mover's root holds nothing of the machine but its
// programs and the two disks it binds, so such a link leads nowhere, nor
// does one into the root as its runtime directory shows it, while the
// cache's own files are where rsync looks for them, and a link to
// elsewhere on those disks still leads there.
func TestTheMoverFollowsNoLinkSwappedInAfterItsSetUp(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	install(t, c, "rsync")
	programIn(t, files, "rsync")
	mover := MoverInput{Pool: "media", From: "/mnt/racksail/fast/.cache/media", To: "/mnt/racksail/media.array", Schedule: system.Schedule{Every: "daily", At: "03:40"}}
	for _, dir := range []string{"/mnt/racksail/fast", "/mnt/racksail/fast/.cache", mover.From, "/mnt/racksail/fast/other", mover.To} {
		if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: dir, Mode: 0o755}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{mover.From + "/film.mkv", "/mnt/racksail/fast/other/film.mkv"} {
		if _, err := WriteFile.Call(ctx, c, WriteFileInput{Path: f, Content: []byte("frames"), Mode: 0o644}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, "/etc/shadow", []byte("root:$y$secret:20000:0:99999:7:::\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureMover.Call(ctx, c, mover, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	unit, err := m.Backend().Units.ReadUnit(ctx, system.MoverUnitName("media", "service"))
	if err != nil {
		t.Fatal(err)
	}
	view := readConfinedView(t, files, unit)
	if where, err := view.resolve(ctx, mover.From+"/film.mkv"); err != nil || where != mover.From+"/film.mkv" {
		t.Fatalf("the cache's file is at %q, %v, for the mover", where, err)
	}

	// The account's links, and the cache's directory swapped for a link
	// to one, which lies where the file operations may link.
	account := system.AccountsDir + "/bob"
	if err := files.Mkdir(ctx, account, 0o750, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "/etc", account+"/x"); err != nil {
		t.Fatal(err)
	}
	relink := func(target string) {
		t.Helper()
		if _, err := RemovePath.Call(ctx, c, RemovePathInput{Path: mover.From, Recursive: true}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureSymlink.Call(ctx, c, EnsureSymlinkInput{Path: mover.From, Target: target}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	relink(account + "/x")
	if where, err := view.onMachine(ctx, mover.From+"/shadow"); err != nil || where != "/etc/shadow" {
		t.Fatalf("on the machine the cache's directory leads to %q, %v", where, err)
	}
	if where, err := view.resolve(ctx, mover.From+"/shadow"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the mover reaches %q, %v, through the swapped link", where, err)
	}

	// Its root, where the runtime directory holds it, through a link on
	// the cache's disk, which whoever writes to the pool can make: in
	// sight there, that would lead to the machine's programs, writable,
	// and rsync would move them onto the pool's disks.
	if err := files.Symlink(ctx, system.ConfinedRoot+"/bin", "/mnt/racksail/fast/z"); err != nil {
		t.Fatal(err)
	}
	relink("/mnt/racksail/fast/z")
	exposed := readConfinedView(t, files, withoutHidingTheRoot(t, unit))
	if where, err := exposed.resolve(ctx, mover.From+"/rsync"); err != nil || where != "/usr/bin/rsync" {
		t.Fatalf("with the root in sight in the runtime directory, the mover reaches %q, %v", where, err)
	}
	if where, err := view.resolve(ctx, mover.From+"/rsync"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the mover reaches %q, %v, through its root in the runtime directory", where, err)
	}

	// A link to elsewhere on the disks it binds.
	relink("/mnt/racksail/fast/other")
	if where, err := view.resolve(ctx, mover.From+"/film.mkv"); err != nil || where != "/mnt/racksail/fast/other/film.mkv" {
		t.Errorf("a link on the cache's disk leads the mover to %q, %v", where, err)
	}
}
