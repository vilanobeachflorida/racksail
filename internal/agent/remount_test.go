package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// holding has what find returns be the only hold of a module, until the
// test ends.
func holding(t *testing.T, find func(mounts []string) *Hold) {
	t.Helper()
	remountHooks.Lock()
	before := remountHooks.list
	remountHooks.list = nil
	remountHooks.Unlock()
	OnRemount("test", func(_ context.Context, _ *Env, mounts []string) (*Hold, error) { return find(mounts), nil })
	patience := lettingGo
	lettingGo = 20 * time.Millisecond
	t.Cleanup(func() {
		remountHooks.Lock()
		defer remountHooks.Unlock()
		remountHooks.list, lettingGo = before, patience
	})
}

// takenIn takes two disks of an old server in read-only and joins them,
// and returns what makes them writable.
func takenIn(t *testing.T, m *sim.Machine, c *Local) RemountPoolInput {
	t.Helper()
	ctx := context.Background()
	install(t, c, "mergerfs")
	in := RemountPoolInput{Name: "array"}
	files := m.Backend().Files
	for _, dir := range []string{"/mnt", "/mnt/racksail", "/mnt/racksail/array.disk2", "/mnt/racksail/array.disk2/media"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	union := UnionMountInput{Name: "array", Description: "Racksail pool array", Create: "epmfs", ReadOnly: true}
	for i := 1; i <= 2; i++ {
		serial := fmt.Sprintf("E000%d", i)
		if err := m.AddDisk(system.Disk{Name: fmt.Sprintf("sd%c", 'p'+i), Model: "SIM HDD", Serial: serial, SizeBytes: 8e12,
			Partitions: []system.Partition{{Number: 1, SizeBytes: 8e12 - 32768, FSType: "xfs", UUID: "uuid-" + serial}}}); err != nil {
			t.Fatal(err)
		}
		mount := PoolMountInput{Name: fmt.Sprintf("array.disk%d", i), Description: "A disk of the Racksail pool array", Source: "/dev/disk/by-id/ata-SIM_HDD_" + serial + "-part1", FSType: "xfs", Options: []string{"noatime"}, ReadOnly: true}
		if _, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		mount.ReadOnly = false
		in.Mounts = append(in.Mounts, mount)
		union.Branches = append(union.Branches, system.UnionBranch{Path: "/mnt/racksail/" + mount.Name})
	}
	if _, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	union.ReadOnly = false
	in.Unions = []UnionMountInput{union}
	return in
}

// readOnly says of each mount of the pool whether it is read-only.
func readOnly(t *testing.T, m *sim.Machine) map[string]bool {
	t.Helper()
	mounts, err := m.Backend().Mounts.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, mt := range mounts {
		if name, ok := strings.CutPrefix(mt.Target, "/mnt/racksail/"); ok {
			out[name] = slices.Contains(mt.Options, "ro")
		}
	}
	return out
}

// A union an earlier version of Racksail mounted takes where new files go
// while it stays mounted, whatever uses it. One that is read-only, which
// gets no files, only has its unit written for when it is mounted again.
func TestUnionsTakeWhereFilesGoWhileMounted(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	in := takenIn(t, m, c)
	const unit, where = "mnt-racksail-array.mount", "/mnt/racksail/array"
	before := regexp.MustCompile(`func\.create=.*,ignorepponrename=true`)
	// asBefore mounts the union with the unit the earlier version wrote.
	asBefore := func() {
		t.Helper()
		content, err := b.Units.ReadUnit(ctx, unit)
		if err != nil || !before.Match(content) {
			t.Fatalf("the union's unit: %s, %v", content, err)
		}
		if err := errors.Join(b.Units.Stop(ctx, unit), b.Units.WriteUnit(ctx, unit, before.ReplaceAll(content, []byte("category.create=epmfs"))),
			b.Units.DaemonReload(ctx), b.Units.Start(ctx, unit)); err != nil {
			t.Fatal(err)
		}
	}
	options := func() string {
		t.Helper()
		var out []string
		for _, name := range []string{"func.create", "func.mkdir", "func.mknod", "func.symlink", "ignorepponrename"} {
			v, err := b.Mounts.UnionOption(ctx, where, name)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return strings.Join(out, " ")
	}
	written := func() bool {
		t.Helper()
		content, err := b.Units.ReadUnit(ctx, unit)
		if err != nil {
			t.Fatal(err)
		}
		return before.Match(content)
	}
	union := in.Unions[0]
	union.ReadOnly = true
	asBefore()
	if res, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{}); err != nil || !res.Changed || !written() || options() != "epmfs epmfs epmfs epmfs false" {
		t.Errorf("one that is read-only = %+v, %v, with %s", res, err, options())
	}

	if _, err := RemountPool.Call(ctx, c, in, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	union.ReadOnly = false
	asBefore()
	defer m.Open("smbd", "", where+"/media")()
	if res, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{Check: true}); err != nil || !res.Changed || written() || options() != "epmfs epmfs epmfs epmfs false" {
		t.Errorf("only asked about, it = %+v, %v, with %s", res, err, options())
	}
	if res, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{}); err != nil || !res.Changed || !written() || options() != "mspmfs mfs mspmfs mspmfs true" {
		t.Errorf("one in use = %+v, %v, with %s", res, err, options())
	}
	if res, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{}); err != nil || res.Changed {
		t.Errorf("again = %+v, %v", res, err)
	}
	// Told otherwise since, with the unit as it should be.
	if err := b.Mounts.SetUnionOption(ctx, where, "func.mkdir", "epmfs"); err != nil {
		t.Fatal(err)
	}
	res, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{})
	want := []system.Effect{{Type: system.EffectStorage, Action: "set", Target: where, Detail: "func.mkdir=mfs"}}
	if err != nil || !slices.Equal(res.Effects, want) || options() != "mspmfs mfs mspmfs mspmfs true" {
		t.Errorf("told otherwise since, it = %+v, %v, with %s", res, err, options())
	}
	// Other directories to join are another matter.
	union.Branches = union.Branches[:1]
	if _, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{}); !ErrMountInUse.Is(err) {
		t.Errorf("with a disk less while it is in use: %v", err)
	}
}

// What the server runs on a pool stops while the pool is made writable, all
// of its disks at once, and starts again after. Whatever goes wrong, the pool
// is as it was and what stopped runs again.
func TestRemountAPoolThatIsUsed(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	b := m.Backend()
	in := takenIn(t, m, c)
	all := func(ro bool) map[string]bool {
		return map[string]bool{"array": ro, "array.disk1": ro, "array.disk2": ro}
	}
	const stopped, writable, asItWas = "stopped", "started on a writable pool", "started on a read-only pool"
	var did []string
	letGo := func() error { return nil }
	holding(t, func(mounts []string) *Hold {
		if !slices.Contains(mounts, "/mnt/racksail/array") {
			t.Errorf("asked who uses %v", mounts)
		}
		return &Hold{
			Effects: []system.Effect{{Type: system.EffectService, Action: "restart", Target: "smbd.service"}}, Units: []string{"smbd.service"},
			LetGo: func(context.Context) error { did = append(did, stopped); return letGo() },
			Again: func(context.Context) error {
				switch now := readOnly(t, m); {
				case maps.Equal(now, all(false)):
					did = append(did, writable)
				case maps.Equal(now, all(true)):
					did = append(did, asItWas)
				default:
					did = append(did, fmt.Sprint("started on ", now))
				}
				return nil
			},
		}
	})
	run := func(opts CallOptions, want ...string) (Result, error) {
		t.Helper()
		did = nil
		res, err := RemountPool.Call(ctx, c, in, opts)
		if !slices.Equal(did, want) {
			t.Errorf("did %v, want %v (%v)", did, want, err)
		}
		return res, err
	}
	closed := m.Open("smbd", "smbd.service", "/mnt/racksail/array.disk2/media")
	m.Open("mergerfs", "mnt-racksail-array.mount", "/mnt/racksail/array.disk1/media/film.mkv")

	// Somebody else's program is named, and nothing stops for it.
	leave := m.Open("bash", "", "/mnt/racksail/array/media")
	if _, err := run(CallOptions{}); !ErrMountInUse.Is(err) || !strings.Contains(err.Error(), "bash (") || strings.Contains(err.Error(), "smbd") || strings.Contains(err.Error(), "mergerfs") {
		t.Errorf("with a shell in it: %v", err)
	}
	leave()
	if res, err := run(CallOptions{Check: true}); err != nil || !res.Changed || res.Effects[0].Target != "smbd.service" ||
		!slices.ContainsFunc(res.Effects, func(e system.Effect) bool { return e.Action == "mount" && e.Target == "/mnt/racksail/array.disk2" }) {
		t.Errorf("preview = %+v, %v", res, err)
	}
	// What doesn't stop, or leaves a file open.
	letGo = func() error { return errors.New("it won't stop") }
	if _, err := run(CallOptions{}, stopped, asItWas); err == nil || !strings.Contains(err.Error(), "it won't stop") {
		t.Errorf("with a service that doesn't stop: %v", err)
	}
	letGo = func() error { return nil }
	if _, err := run(CallOptions{}, stopped, asItWas); err == nil || !strings.Contains(err.Error(), "mnt-racksail-array.disk2.mount") {
		t.Errorf("with a file open still: %v", err)
	}
	letGo = func() error { closed(); return nil }
	// Something has the disk mounted where nobody looks, which keeps it
	// read-only.
	pin := system.PinsDir + "/docker/plex/0"
	if err := b.Pins.Pin(ctx, system.DataDisksDir, "array.disk2/media", pin, false); err != nil {
		t.Fatal(err)
	}
	if _, err := run(CallOptions{}, stopped, asItWas); !ErrMountInUse.Is(err) || !strings.Contains(err.Error(), "/mnt/racksail/array.disk2 is still in use") {
		t.Errorf("with a mount left: %v", err)
	}
	for _, unit := range []string{"mnt-racksail-array.mount", "mnt-racksail-array.disk1.mount", "mnt-racksail-array.disk2.mount"} {
		if raw, err := b.Units.ReadUnit(ctx, unit); err != nil || !bytes.Contains(raw, []byte("Options=ro,")) && !bytes.Contains(raw, []byte(",ro,")) {
			t.Errorf("%s isn't read-only at the next start: %s, %v", unit, raw, err)
		}
	}
	if err := b.Pins.Unpin(ctx, pin); err != nil {
		t.Fatal(err)
	}

	if res, err := run(CallOptions{}, stopped, writable); err != nil || !res.Changed {
		t.Errorf("remount = %+v, %v", res, err)
	}
	if res, err := run(CallOptions{}); err != nil || res.Changed {
		t.Errorf("remount again = %+v, %v", res, err)
	}
}

// What starts on mounts waits while a pool is mounted another way, so an app
// its engine or the panel starts meanwhile doesn't start on the empty
// directory under a mount point, and starts on the pool as it is after.
func TestNothingStartsWhileAPoolIsRemounted(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	in := takenIn(t, m, c)
	stopped := make(chan struct{}, 2)
	var again atomic.Bool
	holding(t, func([]string) *Hold {
		again.Store(false)
		return &Hold{
			LetGo: func(context.Context) error {
				stopped <- struct{}{}
				time.Sleep(50 * time.Millisecond)
				return nil
			},
			Again: func(context.Context) error { again.Store(true); return nil },
		}
	})
	type start struct {
		again    bool
		writable []string
	}
	started := make(chan start)
	go func() {
		<-stopped
		_, release := SettledMounts(ctx)
		defer release()
		s := start{again: again.Load()}
		mounts, err := m.Backend().Mounts.List(ctx)
		if err != nil {
			t.Error(err)
		}
		for _, mt := range mounts {
			if name, ok := strings.CutPrefix(mt.Target, "/mnt/racksail/"); ok && !slices.Contains(mt.Options, "ro") {
				s.writable = append(s.writable, name)
			}
		}
		slices.Sort(s.writable)
		started <- s
	}()
	if _, err := RemountPool.Call(ctx, c, in, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if s := <-started; !s.again || !slices.Equal(s.writable, []string{"array", "array.disk1", "array.disk2"}) {
		t.Errorf("started with what stopped started again %v, on the writable %v", s.again, s.writable)
	}

	// A remount waits for what has the mounts as they are, which doesn't
	// wait for itself meanwhile.
	settled, release := SettledMounts(ctx)
	back := in
	back.Mounts = slices.Clone(in.Mounts)
	for i := range back.Mounts {
		back.Mounts[i].ReadOnly = true
	}
	back.Unions = slices.Clone(in.Unions)
	back.Unions[0].ReadOnly = true
	done := make(chan error)
	go func() {
		_, err := RemountPool.Call(ctx, c, back, CallOptions{})
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("remounted while held: %v", err)
	default:
	}
	if inner, innerRelease := SettledMounts(settled); inner != settled {
		t.Error("what has the mounts as they are waited for itself")
	} else {
		innerRelease()
	}
	release()
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if ro := readOnly(t, m); !maps.Equal(ro, map[string]bool{"array": true, "array.disk1": true, "array.disk2": true}) {
		t.Errorf("read-only again: %v", ro)
	}
}
