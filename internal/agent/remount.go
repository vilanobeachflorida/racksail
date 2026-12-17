package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Hold is what a module has running on mounts: apps whose folders are
// there, or a server of files. A mount can only be changed while nothing
// has it open, so what runs there stops for the moment that takes.
type Hold struct {
	// Effects say what is interrupted, for previews and records.
	Effects []system.Effect
	// Units are the systemd units whose processes have files open there,
	// none of which do once LetGo has returned.
	Units []string
	// LetGo stops what runs there. Again starts it again on what is mounted
	// by then, and is called whatever became of the mounts.
	LetGo func(ctx context.Context) error
	Again func(ctx context.Context) error
}

// remountHooks find the modules' holds.
var remountHooks struct {
	sync.Mutex
	list []remountHook
}

type remountHook struct {
	name string
	find func(ctx context.Context, env *Env, mounts []string) (*Hold, error)
}

// OnRemount registers what finds a module's hold on mounts, given by their
// mount points, before they are mounted another way. It returns nil when
// the module has nothing there.
func OnRemount(name string, find func(ctx context.Context, env *Env, mounts []string) (*Hold, error)) {
	remountHooks.Lock()
	defer remountHooks.Unlock()
	remountHooks.list = append(remountHooks.list, remountHook{name: name, find: find})
}

// mountsChanging keeps what modules start on mounts from starting while
// whileFree mounts them another way: an app pinned and started then would
// keep the empty directory under a mount point, or the mount as it was,
// and nothing would start it again.
var mountsChanging sync.RWMutex

// mountsSettled marks a context whose holder keeps mounts as they are, or
// changes them.
type mountsSettled struct{}

// SettledMounts waits until no mount is being mounted another way and keeps
// mounts as they are until release is called, so what is pinned and started
// meanwhile is on them as they are then. The context it returns marks that,
// as one a change of mounts passes on does: given such a context, it waits
// for nothing.
func SettledMounts(ctx context.Context) (context.Context, func()) {
	if ctx.Value(mountsSettled{}) != nil {
		return ctx, func() {}
	}
	mountsChanging.RLock()
	var once sync.Once
	return context.WithValue(ctx, mountsSettled{}, true), func() { once.Do(mountsChanging.RUnlock) }
}

// whileFree runs change, which mounts what is at the mount points another
// way, while nothing uses them: what modules have there lets go first and
// starts again afterwards. When another program has something open there,
// nothing is interrupted and nothing changes. It returns the effects, those
// of the interruption first. change is given the context to do all it does
// with, which keeps the mounts as they are for it alone.
func whileFree(ctx context.Context, env *Env, mounts []string, effects []system.Effect, change func(ctx context.Context) error) ([]system.Effect, error) {
	if !env.Check && ctx.Value(mountsSettled{}) == nil {
		mountsChanging.Lock()
		defer mountsChanging.Unlock()
		ctx = context.WithValue(ctx, mountsSettled{}, true)
	}
	remountHooks.Lock()
	hooks := slices.Clone(remountHooks.list)
	remountHooks.Unlock()
	var holds []*Hold
	var all []system.Effect
	// A union has files open on the disks it joins, for whoever uses it.
	units := make([]string, 0, len(mounts))
	for _, m := range mounts {
		units = append(units, system.UnitNameForPath(m)+".mount")
	}
	for _, h := range hooks {
		hold, err := h.find(ctx, env, mounts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", h.name, err)
		}
		if hold != nil {
			holds, all, units = append(holds, hold), append(all, hold.Effects...), append(units, hold.Units...)
		}
	}
	all = append(all, effects...)
	if env.Check {
		return all, nil
	}
	if err := othersIn(ctx, env, mounts, units); err != nil {
		return nil, err
	}
	var err error
	gone := 0
	for ; gone < len(holds) && err == nil; gone++ {
		err = holds[gone].LetGo(ctx)
	}
	if err == nil {
		err = change(ctx)
	}
	if err != nil {
		// A program that came since says more than that a mount is busy.
		if in := othersIn(ctx, env, mounts, units); ErrMountInUse.Is(in) {
			err = in
		}
	}
	for _, h := range slices.Backward(holds[:gone]) {
		err = errors.Join(err, h.Again(context.WithoutCancel(ctx)))
	}
	if err != nil {
		return nil, err
	}
	return all, nil
}

// othersIn fails when a program that isn't of one of the units has
// something open at the mount points, and names those that do.
func othersIn(ctx context.Context, env *Env, mounts, units []string) error {
	var names []string
	for _, m := range mounts {
		users, err := env.System.Mounts.Users(ctx, m)
		if err != nil {
			return err
		}
		for _, u := range users {
			name := fmt.Sprintf("%s (%d)", u.Command, u.PID)
			if !slices.Contains(units, u.Unit) && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	return ErrMountInUse.New("mount", mounts[len(mounts)-1], "programs", strings.Join(names, ", "))
}

// mountChange is how something is to be mounted: what its unit says then,
// and whether that is read-only.
type mountChange struct {
	unit, where string
	content     []byte
	readOnly    bool
}

// lettingGo is how long mountAgain waits for a mount that is busy still: a
// union closes the files it had open on a disk a moment after the last
// program that used them is gone.
var lettingGo = 5 * time.Second

// unmountFor stops a mount's unit, trying again while it is busy.
func unmountFor(ctx context.Context, env *Env, unit string) error {
	st, err := env.System.Units.Status(ctx, unit)
	if err != nil || !st.Active() {
		return err
	}
	for until := time.Now().Add(lettingGo); ; {
		err := env.System.Units.Stop(ctx, unit)
		if err == nil || !time.Now().Before(until) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(lettingGo / 20):
		}
	}
}

// mountAgain mounts what is mounted already another way, the changes in the
// order they are mounted in. between, if any, runs while none of them is
// mounted. When one can't be, all are mounted as they were.
func mountAgain(ctx context.Context, env *Env, changes []mountChange, between func() error) error {
	before := make([]mountChange, len(changes))
	for i, c := range changes {
		content, err := env.System.Units.ReadUnit(ctx, c.unit)
		if err != nil {
			return err
		}
		before[i] = mountChange{unit: c.unit, where: c.where, content: content}
	}
	err := func() error {
		for _, c := range slices.Backward(changes) {
			if err := unmountFor(ctx, env, c.unit); err != nil {
				return err
			}
		}
		if between != nil {
			if err := between(); err != nil {
				return err
			}
		}
		for _, c := range changes {
			if _, err := startMount(ctx, env, c, nil, false); err != nil {
				return err
			}
		}
		return mountedAs(ctx, env, changes)
	}()
	if err == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	for _, c := range slices.Backward(changes) {
		// One that is busy is still mounted as it was.
		_ = env.System.Units.Stop(ctx, c.unit)
	}
	for _, c := range before {
		_, back := startMount(ctx, env, c, nil, false)
		err = errors.Join(err, back)
	}
	return err
}

// mountedAs checks that the changes are mounted the way they say: a disk
// something still has mounted read-only, where nobody sees it, is mounted
// read-only whatever was asked, which mount(8) only warns of.
func mountedAs(ctx context.Context, env *Env, changes []mountChange) error {
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return err
	}
	for _, c := range changes {
		i := slices.IndexFunc(mounts, func(m system.Mount) bool { return m.Target == c.where })
		if i < 0 || slices.Contains(mounts[i].Options, "ro") != c.readOnly {
			return ErrMountInUse.New("mount", c.where, "programs", "something else has it mounted")
		}
	}
	return nil
}

// RemountPoolInput is how all that a pool mounts is to be mounted.
type RemountPoolInput struct {
	Name   string               `json:"name" doc:"The pool's name"`
	Disks  []EncryptedDiskInput `json:"disks,omitempty" doc:"Its encrypted disks, opened again when they are open the other way"`
	Mounts []PoolMountInput     `json:"mounts,omitempty" doc:"Its disks, or its one filesystem"`
	ZPools []ImportZpoolInput   `json:"zpools,omitempty" doc:"Its ZFS pools"`
	Unions []UnionMountInput    `json:"unions,omitempty" doc:"The unions of its disks, in the order they are mounted in"`
}

// Validate implements Input.
func (in RemountPoolInput) Validate() error {
	if err := checkMountPoint(system.DataDisksDir + "/" + in.Name); err != nil {
		return err
	}
	var errs []error
	for _, d := range in.Disks {
		errs = append(errs, d.Validate())
	}
	for _, m := range in.Mounts {
		errs = append(errs, m.Validate())
	}
	for _, z := range in.ZPools {
		errs = append(errs, z.Validate())
	}
	for _, u := range in.Unions {
		errs = append(errs, u.Validate())
	}
	return errors.Join(errs...)
}

// RemountPool mounts a pool that is read-only writable, or the other way
// round.
var RemountPool = Register(Def[RemountPoolInput, Result]{
	Name:    "RemountPool",
	Summary: "Switch a mounted pool between read-only and writable",
	Description: "Mounts all that a pool has mounted the other way, read-only or writable, again as it is to be: its disks, ZFS pools and unions, in one go. " +
		"The apps and file servers that use it stop for that moment and start again. When another program has something open there, it is named and " +
		"nothing changes, and when something can't be mounted, all is mounted as it was. What isn't mounted, or is as it is to be, is left alone.",
	Sensitive: true,
	Effects: func(in RemountPoolInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "mount", Target: system.DataDisksDir + "/" + in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in RemountPoolInput) (Result, error) {
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return Result{}, err
		}
		// apart says whether something is mounted there the other way.
		apart := func(name string, readOnly bool) bool {
			return slices.ContainsFunc(mounts, func(m system.Mount) bool {
				return m.Target == system.DataDisksDir+"/"+name && slices.Contains(m.Options, "ro") != readOnly
			})
		}
		var zpools []system.ZPool
		if len(in.ZPools) > 0 {
			if zpools, err = importedPools(ctx, env); err != nil {
				return Result{}, err
			}
		}
		check := *env
		check.Check = true
		var changes []mountChange
		var places []string
		var effects []system.Effect
		// What isn't a mount of its own unit is switched in between.
		var between []func(ctx context.Context) error
		for _, d := range in.Mounts {
			if !apart(d.Name, d.ReadOnly) {
				continue
			}
			look, err := lookAtMount(ctx, env, d)
			if err != nil {
				return Result{}, err
			}
			places = append(places, look.change.where)
			if look.data == nil {
				changes = append(changes, look.change)
				continue
			}
			// The pool with the server's own data stays mounted: only what
			// its place here lets everyone else do changes.
			res, err := showDataPool(ctx, &check, *look.data, d)
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, res.Effects...)
			between = append(between, func(ctx context.Context) error {
				_, err := showDataPool(ctx, env, *look.data, d)
				return err
			})
		}
		for _, z := range in.ZPools {
			if !slices.ContainsFunc(zpools, func(p system.ZPool) bool { return p.Name == z.Name && p.ReadOnly != z.ReadOnly }) {
				continue
			}
			res, err := ImportZpool.def.Run(ctx, &check, z)
			if err != nil {
				return Result{}, err
			}
			places, effects = append(places, z.Mountpoint), append(effects, res.Effects...)
			between = append(between, func(ctx context.Context) error {
				_, err := ImportZpool.def.Run(ctx, env, z)
				return err
			})
		}
		if len(places) == 0 && !slices.ContainsFunc(in.Unions, func(u UnionMountInput) bool { return apart(u.Name, u.ReadOnly) }) {
			return Unchanged(), nil
		}
		// A disk whose container isn't open, such as one to be encrypted,
		// has nothing mounted.
		disks := slices.Clone(in.Disks)
		if len(disks) > 0 {
			open, err := env.System.Crypt.Containers(ctx)
			if err != nil {
				return Result{}, err
			}
			disks = slices.DeleteFunc(disks, func(d EncryptedDiskInput) bool {
				return !slices.ContainsFunc(open, func(c system.CryptContainer) bool { return c.Name == d.Name && c.ReadOnly != d.ReadOnly })
			})
		}
		// A union goes with the disks it joins.
		for _, u := range in.Unions {
			c, current, err := lookAtUnion(ctx, env, u)
			if err != nil {
				return Result{}, err
			}
			if current != nil {
				changes, places = append(changes, c), append(places, c.where)
			}
		}
		for _, c := range changes {
			e, err := startMount(ctx, &check, c, nil, false)
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, e...)
		}
		effects, err = whileFree(ctx, env, places, effects, func(ctx context.Context) error {
			return mountAgain(ctx, env, changes, func() error {
				for _, d := range disks {
					if _, err := OpenEncryptedDisk.def.Run(ctx, env, d); err != nil {
						return err
					}
				}
				for _, change := range between {
					if err := change(ctx); err != nil {
						return err
					}
				}
				return nil
			})
		})
		if err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

// unionJoins reports whether two versions of a union's unit join the same
// directories and have new files go to the same ones. How mergerfs works
// otherwise counts from the next start on: an option of its own is no
// reason to interrupt what uses the union.
func unionJoins(a, b []byte) bool {
	facts := func(unit []byte) [2]string {
		var f [2]string
		for line := range bytes.Lines(unit) {
			text := strings.TrimSpace(string(line))
			if what, ok := strings.CutPrefix(text, "What="); ok {
				f[0] = what
			}
			if options, ok := strings.CutPrefix(text, "Options="); ok {
				for o := range strings.SplitSeq(options, ",") {
					if strings.HasPrefix(o, "category.create=") {
						f[1] = o
					}
				}
			}
		}
		return f
	}
	return facts(a) == facts(b)
}
