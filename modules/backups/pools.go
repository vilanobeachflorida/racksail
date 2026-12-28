package backups

import (
	"context"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What is on a storage pool is there only while its disks are mounted. Without
// them the pool's folder is an empty one on the system disk, or isn't there at
// all: a backup would pass for one that holds the pool's data and have good
// ones forgotten in time, and a restore would fill the system disk.

// poolsWithin is how long after the panel started the server's pools may
// still be on their way: disks take a while to start, and the panel opens the
// encrypted ones itself.
const poolsWithin = 10 * time.Minute

// pools are a server's storage pools, with what is mounted there.
type pools struct {
	list    []capabilities.StoragePool
	mounted map[string]bool
}

// poolsOn looks at a server's pools as they are now. There are none without
// the storage module.
func poolsOn(ctx context.Context, svc *modules.Services, server store.ID, client agent.Client) (pools, error) {
	p := pools{mounted: map[string]bool{}}
	if storage, err := capabilities.Storage.Get(svc.Capabilities); err == nil {
		all, err := storage.Pools(ctx, svc.Store)
		if err != nil {
			return p, err
		}
		p.list = slices.DeleteFunc(all, func(o capabilities.StoragePool) bool { return o.Server != server })
	}
	if len(p.list) == 0 {
		return p, nil
	}
	mounts, err := agent.ListMounts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return p, err
	}
	for _, m := range mounts.Mounts {
		p.mounted[m.Target] = true
	}
	return p, nil
}

// away says why what is at a path can't be reached now: the pool it is on
// isn't mounted, or one of the pool's disks isn't. all is whether that goes
// for all of it rather than for some.
func (p pools) away(dir string) (all bool, err error) {
	for _, o := range p.list {
		within := underAny(dir, []string{o.Mount})
		if within || underAny(o.Mount, []string{dir}) {
			if !p.mounted[o.Mount] {
				err = ErrPoolAway.New("pool", o.Name)
				if within {
					return true, err
				}
				continue
			}
		}
		for _, d := range o.DiskMounts {
			if p.mounted[d] {
				continue
			}
			gone := ErrDiskAway.New("disk", strings.TrimPrefix(path.Base(d), o.Name+"."), "pool", o.Name)
			switch {
			case underAny(dir, []string{d}):
				return true, gone
			case within, underAny(d, []string{dir}):
				err = gone
			}
		}
	}
	return false, err
}

// missing says why nothing of what is at one of some paths can be reached now.
func (p pools) missing(dirs ...string) error {
	for _, dir := range dirs {
		if all, why := p.away(dir); all {
			return why
		}
	}
	return nil
}

// poolsFor looks at a server's pools once those some paths are on are
// mounted. A job, which has a reporter, waits for them while they may still be
// on their way.
func (m *Module) poolsFor(ctx context.Context, svc *modules.Services, server store.ID, client agent.Client, dirs []string, r jobs.Reporter) (pools, error) {
	for told := false; ; told = true {
		p, err := poolsOn(ctx, svc, server, client)
		if err != nil {
			return p, err
		}
		var why error
		for _, dir := range dirs {
			if _, why = p.away(dir); why != nil {
				break
			}
		}
		if why == nil || r == nil || !m.poolsComing() {
			return p, nil
		}
		if !told {
			r.Log(slog.LevelInfo, "Waiting for a storage pool, since the server may have just started", "reason", i18n.From(why).Message)
		}
		select {
		case <-ctx.Done():
			return p, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// poolsComing reports whether pools that aren't mounted may still be on their
// way, as right after the server started.
func (m *Module) poolsComing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Since(m.started) < m.poolsWithin
}

// onlyMounted has work on one server go without what is on its pools that
// aren't mounted, and without folders of its own that aren't there, which it
// then lacks. Of a pool that a disk is missing from, it takes the rest.
func (w *scopeWork) onlyMounted(ctx context.Context, svc *modules.Services, client agent.Client, p pools) error {
	var resources []workResource
	for _, res := range w.Resources {
		var paths []string
		var why error
		for _, dir := range res.Paths {
			all, err := p.away(dir)
			if !all {
				paths = append(paths, dir)
			}
			if why == nil {
				why = err
			}
		}
		if why != nil {
			w.without(Lack{Resource: res.Resource.ID, What: kindTitle(svc.Kinds, res.Resource.Kind) + " " + res.Title}, w.Server, why)
			res.Paths = paths
			if len(paths) == 0 && res.Backup.Dump == nil {
				continue
			}
		}
		resources = append(resources, res)
	}
	var paths []string
	for _, dir := range w.Paths {
		all, why := p.away(dir)
		if why == nil {
			st, err := agent.StatPath.Call(ctx, client, agent.PathInput{Path: dir}, agent.CallOptions{})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if all = err == nil && !st.Exists; all {
				why = ErrFolderGone.New("path", dir)
			}
		}
		if why != nil {
			w.without(Lack{Path: dir, What: dir}, w.Server, why)
		}
		if !all {
			paths = append(paths, dir)
		}
	}
	w.Resources, w.Paths = resources, paths
	return nil
}

// holds reports whether a path is on one of the pools.
func (p pools) holds(dir string) bool {
	return slices.ContainsFunc(p.list, func(o capabilities.StoragePool) bool {
		return underAny(dir, append([]string{o.Mount}, o.DiskMounts...))
	})
}

// keepPools has a restore on one server go without the places on its pools
// that still have files in them, and returns those. Such a place stays as a
// whole: older files between newer ones would ruin what a program keeps there.
// What is where the restore has begun to put files, before it was tried again,
// is its own.
func keepPools(ctx context.Context, client agent.Client, p pools, w *serverRestore, begun []string) ([]string, error) {
	var on []string
	for _, pl := range w.places {
		if p.holds(pl.To) && !slices.Contains(begun, pl.To) {
			on = append(on, pl.To)
		}
	}
	kept, err := heldOn(ctx, client, on)
	if err != nil {
		return nil, err
	}
	w.places = slices.DeleteFunc(w.places, func(pl placement) bool {
		if !slices.Contains(kept, pl.To) {
			return false
		}
		w.asked = slices.DeleteFunc(w.asked, func(asked string) bool { return asked == pl.From })
		return true
	})
	return kept, nil
}

// heldOn are those of some places on a server that have files in them.
func heldOn(ctx context.Context, client agent.Client, places []string) ([]string, error) {
	var held []string
	for some := range slices.Chunk(dedupe(places), maxHeld) {
		res, err := HoldsFiles.Call(ctx, client, HeldInput{Paths: some}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		held = append(held, res.Paths...)
	}
	return held, nil
}
